package main

import "testing"

func TestNewRootCmdBuildsWithoutFlagConflicts(t *testing.T) {
	root := newRootCmd()
	if root == nil {
		t.Fatalf("expected non-nil root command")
	}
	want := []string{"cockpit", "desktop", "worker", "daemon", "_cockpit-left", "_cockpit-center", "_cockpit-right"}
	for _, name := range want {
		found := false
		for _, c := range root.Commands() {
			if c.Name() == name {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected subcommand %q to be registered", name)
		}
	}

	// Verify --workspace flag is wired on all 3 hidden cockpit pane commands.
	for _, paneCmdName := range []string{"_cockpit-left", "_cockpit-center", "_cockpit-right"} {
		for _, c := range root.Commands() {
			if c.Name() == paneCmdName {
				if c.Flags().Lookup("workspace") == nil {
					t.Fatalf("expected --workspace flag on %s", paneCmdName)
				}
			}
		}
	}
}
