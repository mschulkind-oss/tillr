package run

import (
	"os"
	"testing"
)

func TestEndingCapabilityHelpers(t *testing.T) {
	for _, capability := range []string{EndingFooter, EndingCallSuspends, EndingCallBlocks, EndingCallThenMessage} {
		if !IsEndingCapability(capability) {
			t.Errorf("IsEndingCapability(%q) = false", capability)
		}
	}
	if IsEndingCapability("unknown") {
		t.Error("IsEndingCapability accepted unknown")
	}

	for _, capability := range []string{EndingCallSuspends, EndingCallBlocks, EndingCallThenMessage} {
		if !IsCallEnding(capability) {
			t.Errorf("IsCallEnding(%q) = false", capability)
		}
	}
	if IsCallEnding(EndingFooter) {
		t.Error("footer must not be a call ending")
	}
	if !SupportsCallBlocks(EndingCallBlocks) {
		t.Error("call-blocks must support blocking calls")
	}
	if SupportsCallBlocks(EndingCallSuspends) || SupportsCallBlocks(EndingFooter) {
		t.Error("existing ending modes must not change to call-blocks")
	}
}

func TestReadEndingCapabilityAcceptsCallBlocks(t *testing.T) {
	root := t.TempDir()
	fixture := root + "/fixture"
	if err := os.MkdirAll(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	runPath := fixture + "/run-fixture"
	if err := os.WriteFile(runPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture+"/ending-capability", []byte(EndingCallBlocks+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEndingCapability(root, runPath)
	if err != nil || got != EndingCallBlocks {
		t.Fatalf("capability = %q, err = %v", got, err)
	}
	if err := os.WriteFile(fixture+"/ending-capability", []byte("unknown\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadEndingCapability(root, runPath); err == nil {
		t.Fatal("ReadEndingCapability accepted an unknown capability")
	}
}

func TestShippedEndingCapabilities(t *testing.T) {
	for _, tc := range []struct {
		adapter, want string
	}{
		{"pi", EndingFooter},
		{"claude", EndingCallSuspends},
		{"muse", EndingFooter},
		{"agy", EndingFooter},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			capability, err := ReadEndingCapability("../backends", tc.adapter+"/run")
			if err != nil || capability != tc.want {
				t.Fatalf("capability = %q (want %q), err = %v", capability, tc.want, err)
			}
		})
	}
}
