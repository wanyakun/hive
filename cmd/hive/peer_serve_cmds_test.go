package main

import (
	"errors"
	"testing"
)

func TestServeAndPeerCommandsFlags(t *testing.T) {
	serveCmd := newServeCmd()
	if serveCmd == nil || serveCmd.Name() != "serve" {
		t.Fatalf("expected serve command, got %v", serveCmd)
	}
	for _, f := range []string{"listen", "token", "workdir"} {
		if serveCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive serve", f)
		}
	}

	peerCmd := newPeerCmd()
	if peerCmd == nil || peerCmd.Name() != "peer" {
		t.Fatalf("expected peer command, got %v", peerCmd)
	}
	for _, sub := range []string{"add", "ls", "ping", "rm"} {
		found := false
		for _, c := range peerCmd.Commands() {
			if c.Name() == sub {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected subcommand %q on hive peer", sub)
		}
	}

	addCmd, _, err := peerCmd.Find([]string{"add"})
	if err != nil {
		t.Fatalf("find peer add: %v", err)
	}
	for _, f := range []string{"url", "token", "workdir"} {
		if addCmd.Flags().Lookup(f) == nil {
			t.Fatalf("expected --%s flag on hive peer add", f)
		}
	}

	if got := maskPeerToken("supersecret9876"); got != "***9876" {
		t.Fatalf("maskPeerToken = %q, want ***9876", got)
	}
	if got := maskPeerToken("abc"); got != "****" {
		t.Fatalf("maskPeerToken(short) = %q, want ****", got)
	}
	code, msg := parseDaemonCallError(errors.New("[PEER_NOT_FOUND] peer missing"))
	if code != "PEER_NOT_FOUND" || msg != "peer missing" {
		t.Fatalf("parseDaemonCallError = (%q, %q)", code, msg)
	}
}
