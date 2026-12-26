package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/dkll/app/core"
	"github.com/umputun/dkll/app/server/mocks"
)

func TestMain(m *testing.M) {
	tz, err := time.LoadLocation("America/Chicago")
	if err != nil {
		panic(err)
	}
	time.Local = tz
	os.Exit(m.Run())
}

func TestRest_Run(t *testing.T) {
	ds := &mockDataService{}
	srv := RestServer{DataService: ds, Port: freePort(t)}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(time.Millisecond*100, cancel)
	err := srv.Run(ctx)
	assert.EqualError(t, err, "http: Server closed")
}

func TestRest_findCtrl(t *testing.T) {
	ds := &mockDataService{}
	srv := RestServer{DataService: ds}
	ts := httptest.NewServer(srv.router())
	defer ts.Close()

	buff := bytes.Buffer{}
	req := core.Request{Hosts: []string{"xyz"}}
	err := json.NewEncoder(&buff).Encode(req)
	require.NoError(t, err)

	resp, err := http.Post(ts.URL+"/v1/find", "application/json", &buff)
	require.NoError(t, err)
	defer resp.Body.Close() // nolint
	assert.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, req, ds.getReq())
	var recs []core.LogEntry
	assert.NoError(t, json.NewDecoder(resp.Body).Decode(&recs))
	assert.Equal(t, 6, len(recs))
	assert.Equal(t, "5ce8718aef1d7346a5443a1f", recs[0].ID)
	assert.Equal(t, "5ce8718aef1d7346a5443a6f", recs[5].ID)
}

func TestRest_findCtrlFailed(t *testing.T) {
	ds := &mockDataService{}
	srv := RestServer{DataService: ds}
	ts := httptest.NewServer(srv.router())
	defer ts.Close()

	buff := bytes.Buffer{}
	req := core.Request{LastID: "err"} // trigger error
	err := json.NewEncoder(&buff).Encode(req)
	require.NoError(t, err)

	resp, err := http.Post(ts.URL+"/v1/find", "application/json", &buff)
	require.NoError(t, err)
	defer resp.Body.Close() // nolint
	assert.Equal(t, 400, resp.StatusCode)

	resp, err = http.Post(ts.URL+"/v1/find", "application/json", nil)
	require.NoError(t, err)
	defer resp.Body.Close() // nolint
	assert.Equal(t, 400, resp.StatusCode)
}

func TestRest_lastCtrl(t *testing.T) {
	ds := &mockDataService{}
	srv := RestServer{DataService: ds}
	ts := httptest.NewServer(srv.router())
	defer ts.Close()

	rec := core.LogEntry{}
	resp, err := http.Get(ts.URL + "/v1/last")
	require.NoError(t, err)
	defer resp.Body.Close() // nolint
	assert.Equal(t, 200, resp.StatusCode)
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&rec))
	assert.Equal(t, "5ce8718aef1d7346a5443a6f", rec.ID)
}

func TestRest_streamCtrl(t *testing.T) {
	ds := &mockDataService{maxRepeats: 10}
	srv := RestServer{DataService: ds, StreamDuration: 10 * time.Millisecond}
	ts := httptest.NewServer(srv.router())
	defer ts.Close()

	buff := bytes.Buffer{}
	req := core.Request{Hosts: []string{"xyz"}}
	err := json.NewEncoder(&buff).Encode(req)
	require.NoError(t, err)

	st := time.Now()

	resp, err := http.Post(ts.URL+"/v1/stream?timeout=200ms", "application/json", &buff)
	require.NoError(t, err)
	defer resp.Body.Close() // nolint
	assert.Equal(t, 200, resp.StatusCode)
	gotReq := ds.getReq()
	gotReq.LastID = ""
	assert.Equal(t, req, gotReq, "same request except for the id moved with each batch sent")

	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.True(t, time.Since(st) >= time.Millisecond*600, "4 responses slowed by 100 each and + 200ms timeout")
	t.Logf("since=%v", time.Since(st))
	t.Log(string(data))
	recs := strings.Split(string(data), "\n")
	assert.Equal(t, 6*9+1, len(recs), "got 9 chunks")
	assert.Equal(t, `{"id":"5ce8718aef1d7346a5443a1f","host":"h1","container":"c1","pid":0,"msg":"msg1","ts":"2019-05-24T20:54:30-05:00","cts":"0001-01-01T00:00:00Z"}`,
		recs[0])
	assert.Equal(t, `{"id":"5ce8718aef1d7346a5443a6f","host":"h2","container":"c2","pid":0,"msg":"msg6","ts":"2019-05-24T21:03:35-05:00","cts":"0001-01-01T00:00:00Z"}`,
		recs[53])

}

func TestRest_streamCtrlSendsEachRecordOnce(t *testing.T) {
	stored := []core.LogEntry{{ID: "1"}, {ID: "2"}, {ID: "3"}, {ID: "4"}, {ID: "5"}}
	ds := &mocks.DataServiceMock{FindFunc: func(req core.Request) ([]core.LogEntry, error) {
		res := []core.LogEntry{}
		for _, rec := range stored {
			if rec.ID > req.LastID && len(res) < req.Limit {
				res = append(res, rec)
			}
		}
		return res, nil
	}}
	srv := RestServer{DataService: ds, Limit: 2, StreamDuration: 10 * time.Millisecond}
	ts := httptest.NewUnstartedServer(srv.router())
	ts.Config.WriteTimeout = 2 * time.Second
	ts.Start()
	defer ts.Close()

	assert.Equal(t, []string{"2", "3", "4", "5"}, streamIDs(t, ts.URL+"/v1/stream?timeout=100ms", core.Request{LastID: "1"}))
}

func TestRest_streamCtrlOutlivesTimeouts(t *testing.T) {
	const idle, gap = 400 * time.Millisecond, 150 * time.Millisecond
	st := time.Now()
	ds := &mocks.DataServiceMock{FindFunc: func(req core.Request) ([]core.LogEntry, error) {
		next := 1
		if req.LastID != "" {
			next = int(req.LastID[0]-'0') + 1
		}
		if next > 5 || time.Since(st) < time.Duration(next)*gap {
			return []core.LogEntry{}, nil
		}
		return []core.LogEntry{{ID: strconv.Itoa(next)}}, nil
	}}
	srv := RestServer{DataService: ds, Limit: 10, StreamDuration: 10 * time.Millisecond}
	ts := httptest.NewUnstartedServer(srv.router())
	ts.Config.WriteTimeout = 100 * time.Millisecond
	ts.Start()
	defer ts.Close()

	ids := streamIDs(t, ts.URL+"/v1/stream?timeout="+idle.String(), core.Request{})
	assert.Equal(t, []string{"1", "2", "3", "4", "5"}, ids, "active for longer than both the idle and the server write timeouts")
}

func streamIDs(t *testing.T, url string, req core.Request) (ids []string) {
	t.Helper()
	body, err := json.Marshal(req)
	require.NoError(t, err)
	resp, err := http.Post(url, "application/json", bytes.NewReader(body)) //nolint:gosec // test server url
	require.NoError(t, err)
	defer resp.Body.Close() // nolint
	require.Equal(t, 200, resp.StatusCode)

	dec := json.NewDecoder(resp.Body)
	for {
		rec := core.LogEntry{}
		if err := dec.Decode(&rec); err != nil {
			require.ErrorIs(t, err, io.EOF, "stream has to end cleanly")
			return ids
		}
		ids = append(ids, rec.ID)
	}
}

type mockDataService struct {
	req struct {
		sync.Mutex
		v core.Request
	}
	maxRepeats int32
	repeats    atomic.Int32
}

func (m *mockDataService) Find(req core.Request) ([]core.LogEntry, error) {
	m.req.Lock()
	m.req.v = req
	m.req.Unlock()

	if req.LastID == "err" {
		return nil, errors.New("the error")
	}

	if m.maxRepeats > 0 && m.repeats.Add(1) > m.maxRepeats {
		return []core.LogEntry{}, nil
	}

	if m.repeats.Load() == 5 { // slow empty response on req #5
		time.Sleep(100 * time.Millisecond)
		return []core.LogEntry{}, nil
	}

	if m.repeats.Load() > 5 { // slow down responses
		time.Sleep(100 * time.Millisecond)
	}

	ts := time.Date(2019, 5, 24, 20, 54, 30, 0, time.Local)
	tsOffset := time.Minute * time.Duration(m.repeats.Load()-1)
	recs := []core.LogEntry{
		{ID: "5ce8718aef1d7346a5443a1f", Host: "h1", Container: "c1", Msg: "msg1", TS: ts.Add(0*time.Second + tsOffset)},
		{ID: "5ce8718aef1d7346a5443a2f", Host: "h1", Container: "c2", Msg: "msg2", TS: ts.Add(1*time.Second + tsOffset)},
		{ID: "5ce8718aef1d7346a5443a3f", Host: "h2", Container: "c1", Msg: "msg3", TS: ts.Add(2*time.Second + tsOffset)},
		{ID: "5ce8718aef1d7346a5443a4f", Host: "h1", Container: "c1", Msg: "msg4", TS: ts.Add(3*time.Second + tsOffset)},
		{ID: "5ce8718aef1d7346a5443a5f", Host: "h1", Container: "c2", Msg: "msg5", TS: ts.Add(4*time.Second + tsOffset)},
		{ID: "5ce8718aef1d7346a5443a6f", Host: "h2", Container: "c2", Msg: "msg6", TS: ts.Add(5*time.Second + tsOffset)},
	}
	return recs, nil
}

func (m *mockDataService) LastPublished() (entry core.LogEntry, err error) {
	ts := time.Date(2019, 5, 24, 20, 54, 30, 0, time.Local)
	return core.LogEntry{ID: "5ce8718aef1d7346a5443a6f", Host: "h2", Container: "c2", Msg: "msg6", TS: ts.Add(5 * time.Second)}, nil
}

func (m *mockDataService) getReq() core.Request {
	m.req.Lock()
	defer m.req.Unlock()
	return m.req.v

}
