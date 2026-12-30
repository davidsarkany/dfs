package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cutWhenAsked is the context of a request that is cut just when somebody asks for
// the state of the context.
type cutWhenAsked struct {
	context.Context
	answer *cuttableAnswer
}

func (c cutWhenAsked) Err() error {
	c.answer.cut()
	return context.Canceled
}

func TestFailureIsLoggedIfCutAtTheSameTime(t *testing.T) {
	var log strings.Builder
	s := &Server{cfg: Config{Log: slog.New(slog.NewTextHandler(&log, nil))}}
	recorder := httptest.NewRecorder()
	answer := &cuttableAnswer{ResponseWriter: recorder}
	r := httptest.NewRequest(http.MethodPut, "/", nil)
	s.failUpload(answer, r.WithContext(cutWhenAsked{r.Context(), answer}), 0, errors.New("broken database"))
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(log.String(), "broken database") {
		t.Errorf("got status %d, and the log is: %s", recorder.Code, log.String())
	}
}
