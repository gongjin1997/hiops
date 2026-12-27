package httpx_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/httpx"
)

func TestEventPagesStopAtSnapshot(t *testing.T) {
	storage := errors.New("page failed")
	for _, tc := range []struct {
		name     string
		next     []int64
		readErr  error
		want     int64
		complete bool
	}{
		{"new events wait for next poll", []int64{11, 18, 24}, nil, 18, true},
		{"missing last event", nil, nil, 5, false},
		{"reader failure", nil, storage, 5, false},
		{"duplicate", []int64{11, 11}, nil, 11, false},
		{"older event", []int64{4}, nil, 5, false},
		{"past last event", []int64{11, 20}, nil, 11, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			stream, err := httpx.NewSSEWriter(w)
			if err != nil {
				t.Fatal(err)
			}
			pages := httpx.EventPages[int64]{
				Read: func(ctx context.Context, after int64) ([]int64, error) {
					switch after {
					case 0:
						return []int64{2, 5}, nil
					case 5:
						return tc.next, tc.readErr
					default:
						t.Fatalf("unexpected page cursor %d", after)
						return nil, nil
					}
				},
				Fields: func(seq *int64) (int64, string) { return *seq, "item" },
			}
			last, err := pages.SendThrough(t.Context(), stream, 0, 18)
			if last != tc.want || (err == nil) != tc.complete || (tc.readErr != nil && !errors.Is(err, tc.readErr)) {
				t.Fatalf("last=%d err=%v", last, err)
			}
			want := map[int64]int{5: 2, 11: 3, 18: 4}[tc.want]
			if n := strings.Count(w.Body.String(), "event: item\n"); n != want {
				t.Fatalf("delivered %d events, want %d", n, want)
			}
		})
	}
}

func TestEventPagesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := httptest.NewRecorder()
	stream, err := httpx.NewSSEWriter(w)
	if err != nil {
		t.Fatal(err)
	}
	pages := httpx.EventPages[int64]{
		Read:   func(context.Context, int64) ([]int64, error) { cancel(); return []int64{2}, nil },
		Fields: func(seq *int64) (int64, string) { return *seq, "item" },
	}
	last, err := pages.SendThrough(ctx, stream, 1, 2)
	if !errors.Is(err, context.Canceled) || last != 1 || w.Body.Len() != 0 {
		t.Fatalf("last=%d err=%v bytes=%d", last, err, w.Body.Len())
	}
}
