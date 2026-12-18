package httpx_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/httpx"
)

// slowUpload sends a body of n bytes one byte every gap, the way a slow link does,
// and returns the response status line.
func slowUpload(t *testing.T, addr string, n int, gap time.Duration) string {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /upload HTTP/1.1\r\nHost: test\r\nContent-Length: %d\r\n\r\n", n)
	for i := 0; i < n; i++ {
		time.Sleep(gap)
		if _, err := conn.Write([]byte("x")); err != nil {
			return "write failed"
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "no response"
	}
	return strings.TrimSpace(line)
}

func newSlowServer(t *testing.T, allow bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allow {
			httpx.AllowLongTransfer(w)
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func TestAllowLongTransferOutlivesServerDeadline(t *testing.T) {
	// The body takes about 800ms, well past the server's 300ms read deadline.
	if got := slowUpload(t, newSlowServer(t, true).Listener.Addr().String(), 8, 100*time.Millisecond); got != "HTTP/1.1 200 OK" {
		t.Fatalf("slow upload with AllowLongTransfer: got %q, want 200", got)
	}
	if got := slowUpload(t, newSlowServer(t, false).Listener.Addr().String(), 8, 100*time.Millisecond); got == "HTTP/1.1 200 OK" {
		t.Fatalf("slow upload without AllowLongTransfer should be cut off by the server deadline")
	}
}
