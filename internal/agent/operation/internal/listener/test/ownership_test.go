package listener_test

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
	"time"

	"hiops/internal/agent/operation/internal/listener"
)

func TestListenerOwnership(t *testing.T) {
	foreign := strings.Replace(listen4, "424242", "555555", 1)
	for _, tc := range []struct{ name, data string }{
		{"other-process", foreign},
		{"different-port", strings.Replace(listen4, "1F90", "1F91", 1)},
		{"not-listening", strings.Replace(listen4, " 0A ", " 01 ", 1)},
		{"zero-inode", strings.Replace(listen4, "424242", "0", 1)},
		{"no-rows", header + "\n"},
		{"unterminated-match", strings.TrimSuffix(listen4, "\n")},
		{"partial-after-match", listen4 + "   1: 0100007F"},
		{"missing-fields", listen4 + "   1: 0100007F:1F90 00000000:0000 0A\n"},
		{"oversized-after-match", listen4 + strings.Repeat(" ", 64<<10) + listen4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if listener.Owns(t.Context(), process("tcp", []byte(tc.data)), 8080) {
				t.Fatal("reported ownership without reliable evidence")
			}
		})
	}
	t.Run("large-foreign-table", func(t *testing.T) {
		data := largeTable(foreign, oldLimit+len(foreign)+1, true)
		if listener.Owns(t.Context(), process("tcp", data), 8080) {
			t.Fatal("matched another process's listener beyond the old limit")
		}
	})
	t.Run("no-descriptors", func(t *testing.T) {
		proc := process("tcp6", []byte(listen6))
		delete(proc, "fd/7")
		if listener.Owns(t.Context(), proc, 8080) {
			t.Fatal("matched a listener without a descriptor")
		}
	})
}

// Only replace reads of net/tcp. Directory and symlink operations still use
// the synthetic process, including the descriptor check after the final read.
type tcpSource struct {
	fstest.MapFS
	read func([]byte) (int, error)
}

func (proc tcpSource) Open(name string) (fs.File, error) {
	file, err := proc.MapFS.Open(name)
	if err != nil || name != "net/tcp" {
		return file, err
	}
	return tcpFile{file, proc.read}, nil
}

type tcpFile struct {
	fs.File
	read func([]byte) (int, error)
}

func (file tcpFile) Read(p []byte) (int, error) {
	return file.read(p)
}

func TestListenerReadErrors(t *testing.T) {
	broken := func() io.Reader {
		return io.MultiReader(strings.NewReader(listen4), iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	for _, tc := range []struct {
		name string
		tcp  io.Reader
		tcp6 string
		want bool
	}{
		{"short-reads", iotest.OneByteReader(strings.NewReader(listen4)), "", true},
		{"eof-with-data", iotest.DataErrReader(strings.NewReader(listen4)), "", true},
		{"first-read", iotest.ErrReader(fs.ErrPermission), "", false},
		{"error-with-match", iotest.DataErrReader(broken()), "", false},
		{"error-after-match", broken(), "", false},
		{"discard-earlier-match", broken(), header + "\n", false},
		{"independent-ipv6-match", broken(), listen6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proc := tcpSource{process("tcp", nil), tc.tcp.Read}
			if tc.tcp6 != "" {
				proc.MapFS["net/tcp6"] = &fstest.MapFile{Data: []byte(tc.tcp6)}
			}
			if got := listener.Owns(t.Context(), proc, 8080); got != tc.want {
				t.Fatalf("ownership = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestListenerCancellation(t *testing.T) {
	t.Run("expired-deadline", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
		defer cancel()
		if listener.Owns(ctx, process("tcp", []byte(listen4)), 8080) {
			t.Fatal("ignored expired caller deadline")
		}
	})
	t.Run("during-read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		proc := tcpSource{process("tcp", nil), func(p []byte) (int, error) {
			if ctx.Err() != nil {
				t.Fatal("continued reading after cancellation")
			}
			cancel()
			return copy(p, listen4), nil
		}}
		if listener.Owns(ctx, proc, 8080) || ctx.Err() != context.Canceled {
			t.Fatal("expected an inconclusive scan canceled during the matching read")
		}
	})
}

func TestListenerConcurrentClose(t *testing.T) {
	for _, change := range []string{"closed", "reused", "moved"} {
		t.Run(change, func(t *testing.T) {
			// Stop the reader between the matching row and EOF. The channels
			// order the descriptor change without timing assumptions or sleeps.
			atEOF, resume := make(chan struct{}), make(chan struct{})
			rows := strings.NewReader(listen4)
			proc := tcpSource{process("tcp", nil), func(p []byte) (int, error) {
				n, err := rows.Read(p)
				if err == io.EOF {
					close(atEOF)
					<-resume
				}
				return n, err
			}}
			result := make(chan bool, 1)
			go func() { result <- listener.Owns(t.Context(), proc, 8080) }()
			select {
			case <-result:
				t.Fatal("returned before the end of the table")
			case <-atEOF:
				switch change {
				case "closed":
					delete(proc.MapFS, "fd/7")
				case "reused":
					proc.MapFS["fd/7"].Data = []byte("socket:[555555]")
				case "moved":
					proc.MapFS["fd/8"] = proc.MapFS["fd/7"]
					delete(proc.MapFS, "fd/7")
				}
				close(resume)
			}
			if <-result {
				t.Fatal("used a stale descriptor")
			}
		})
	}
}
