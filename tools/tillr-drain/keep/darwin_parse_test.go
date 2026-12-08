package keep

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"
)

func buildProcArgs2(argc uint32, exe string, padZeros int, args []string, env []string) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, argc)
	buf.WriteString(exe)
	for i := 0; i < padZeros; i++ {
		buf.WriteByte(0)
	}
	for _, a := range args {
		buf.WriteString(a)
		buf.WriteByte(0)
	}
	for _, e := range env {
		buf.WriteString(e)
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func TestParseDarwinProcArgs(t *testing.T) {
	t.Run("valid buffer with padding and env", func(t *testing.T) {
		raw := buildProcArgs2(3, "/usr/local/bin/tillr-drain", 4, []string{"tillr-drain", "loop", "--lanes=2"}, []string{"PATH=/usr/bin"})
		exe, argv, ok := parseDarwinProcArgs(raw)
		if !ok {
			t.Fatalf("parseDarwinProcArgs returned ok=false")
		}
		if exe != "/usr/local/bin/tillr-drain" {
			t.Fatalf("exe = %q, want /usr/local/bin/tillr-drain", exe)
		}
		want := []string{"tillr-drain", "loop", "--lanes=2"}
		if !reflect.DeepEqual(argv, want) {
			t.Fatalf("argv = %v, want %v", argv, want)
		}
	})

	t.Run("short buffer", func(t *testing.T) {
		if _, _, ok := parseDarwinProcArgs([]byte{1, 0, 0}); ok {
			t.Fatalf("expected ok=false for <4 byte buffer")
		}
	})

	t.Run("zero argc", func(t *testing.T) {
		raw := buildProcArgs2(0, "/bin/sh", 1, nil, nil)
		if _, _, ok := parseDarwinProcArgs(raw); ok {
			t.Fatalf("expected ok=false for argc=0")
		}
	})
}

func TestLoopArgvFromArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
		want []string
		ok   bool
	}{
		{"direct drain binary", []string{"/opt/bin/tillr-drain", "loop", "--lanes=2"}, []string{"loop", "--lanes=2"}, true},
		{"wrapper then drain", []string{"/usr/bin/env", "current-tillr-drain", "loop"}, []string{"loop"}, true},
		{"unrelated process", []string{"/bin/sleep", "10"}, nil, false},
		{"empty argv", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := loopArgvFromArgs(tc.argv)
			if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("loopArgvFromArgs(%v) = (%v, %t), want (%v, %t)", tc.argv, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestParseLsofFieldN(t *testing.T) {
	raw := []byte("p1234\nfcwd\nn/tmp/worktree\nftxt\nn/usr/local/bin/tillr-drain\nn\n")
	got := parseLsofFieldN(raw)
	want := []string{"/tmp/worktree", "/usr/local/bin/tillr-drain"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseLsofFieldN = %v, want %v", got, want)
	}
	if got := parseLsofFieldN(nil); len(got) != 0 {
		t.Fatalf("parseLsofFieldN(nil) = %v, want empty", got)
	}
}
