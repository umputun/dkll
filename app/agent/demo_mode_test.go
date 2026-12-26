package agent

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	docker "github.com/fsouza/go-dockerclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDemoEmitter_Logs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := DemoEmitter{time.Millisecond * 100}
		wr := mockDemoWriter{}
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*1090)
		defer cancel()
		err := d.Logs(docker.LogsOptions{Context: ctx, OutputStream: &wr})
		assert.EqualError(t, err, "context deadline exceeded")
		t.Logf("%+v", wr.Get())
		assert.Equal(t, 10+1, len(wr.Get()), "10 messages with extra \n")
	})
}

func TestDemo_singleLineEntries(t *testing.T) {
	for name, entries := range map[string][]string{"nginx": nginxDemo, "mongo": mongoDemo, "rest": restDemo} {
		for _, entry := range entries {
			assert.NotContains(t, entry, "\n", name)
		}
	}
}

func TestDemoEmitter_LogsPicksEveryEntry(t *testing.T) {
	for name, entries := range map[string][]string{"nginx": nginxDemo, "mongo": mongoDemo, "rest": restDemo} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			wr := mockDemoWriter{}
			d := DemoEmitter{time.Second}
			require.EqualError(t, d.Logs(docker.LogsOptions{Context: ctx, Container: name, OutputStream: &wr}), "context deadline exceeded")
			assert.Contains(t, wr.Get(), entries[len(entries)-1], name)
		})
	}
}

type mockDemoWriter struct {
	sync.Mutex
	bytes.Buffer
}

func (m *mockDemoWriter) Write(p []byte) (int, error) {
	m.Lock()
	defer m.Unlock()
	return m.Buffer.Write(p)
}

func (m *mockDemoWriter) Get() []string {
	m.Lock()
	res := m.String()
	m.Unlock()
	return strings.Split(res, "\n")
}
