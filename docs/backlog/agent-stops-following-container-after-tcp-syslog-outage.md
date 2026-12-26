---
worth: maybe
where: app/agent/docker_logger.go:ContainerLogStreamer.Run
added: 2026-12-26
---
# agent stops following a container after a TCP syslog outage

With TCP syslog as the only destination, a container that logs while the syslog server is down loses its
log stream for good. The syslog write and its one reconnect both fail, `MultiWriter.Write` returns "all
writers failed", and docker's `StdCopy` stops on it. `Run` retries only the daemon's EOF error, so it ends.
The event loop keeps the container in `logStreams` and ignores another start event for it, so nothing is
collected until the container stops and starts again, even after the syslog server is back.

The default UDP protocol and agents that also write files are not affected.

Undecided: how long to retry, and whether to drop, buffer or re-read what was logged during the outage.
Found while reviewing https://github.com/umputun/dkll/pull/70, not caused by it.
