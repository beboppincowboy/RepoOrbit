package platform

import (
	"context"
	"errors"
	"testing"
)

func TestServeUnexpectedWorkerExit(t *testing.T) {
	for _, cause := range []error{nil, errors.New("failed")} {
		err := Serve(t.Context(), func(context.Context) error { return cause }, NewServer("127.0.0.1:0", nil))
		if err == nil || (cause != nil && !errors.Is(err, cause)) {
			t.Fatalf("worker returned %v, Serve returned %v", cause, err)
		}
	}
}
