package main

import (
	"path/filepath"
	"sync"

	"github.com/wappsdev/cpa-balancer/internal/readsock"
)

// reads is the read socket (see package readsock). It lives as long as the tick loop: it opens where
// the loop starts and closes where the loop is stopped. A failure never stops the balancer; every
// tick tries again, since what is in the way may go (the plugin this one replaces still serves it).
var reads struct {
	sync.Mutex
	server  *readsock.Server
	trouble string // why it is not open, logged once
}

// serveReads opens the socket beside the state file unless it is open; done is the loop's own.
func serveReads(done <-chan struct{}) {
	_, _, _, transcripts := loaded()
	reads.Lock()
	defer reads.Unlock()
	select {
	case <-done:
		return // stopped meanwhile: stopReads has closed it, or is about to
	default:
	}
	if reads.server != nil {
		select {
		case <-reads.server.Ended():
			reads.server = nil
		default:
			return
		}
	}
	// The transcripts lie beside the state file, like the socket.
	path := filepath.Join(filepath.Dir(transcripts), readsock.Name)
	server, err := readsock.Open(path, pluginAPI{}, func(m string) { host.Log("error", "cpa-balancer: "+m) })
	if err != nil {
		if why := err.Error(); why != reads.trouble {
			host.Log("warn", "cpa-balancer: the read socket is not open: "+why)
			reads.trouble = why
		}
		return
	}
	reads.server, reads.trouble = server, ""
}

// stopReads closes the socket and removes it.
func stopReads() {
	reads.Lock()
	defer reads.Unlock()
	if reads.server != nil {
		reads.server.Close()
		reads.server = nil
	}
}
