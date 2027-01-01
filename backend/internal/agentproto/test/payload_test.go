package agentproto_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"hiops/internal/agentproto"
)

type cancelOnWrite struct{ stop context.CancelFunc }

func (c cancelOnWrite) Write(b []byte) (int, error) { c.stop(); return len(b), nil }

func TestCopyPayloadBoundsAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, _, err := agentproto.CopyPayload(ctx, cancelOnWrite{cancel}, strings.NewReader("abcd"), 4, make([]byte, 2))
	if !errors.Is(err, context.Canceled) || n != 2 {
		t.Fatalf("canceled after one block n=%d err=%v", n, err)
	}
	n, _, err = agentproto.CopyPayload(t.Context(), io.Discard, strings.NewReader("abcd"), 1, nil)
	if n != 2 || err != nil {
		t.Fatalf("growing source n=%d err=%v", n, err)
	}
}
