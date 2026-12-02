package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthEndpoints(t *testing.T) {
	h := NewHealth()
	m := NewMetrics()
	m.TasksTotal.WithLabelValues("mention", "ok").Inc()
	srv := httptest.NewServer(Handler(h, m))
	defer srv.Close()

	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 64<<10)
		n, _ := resp.Body.Read(buf)
		sb.Write(buf[:n])
		return resp.StatusCode, sb.String()
	}
	if code, _ := get("/healthz"); code != 200 {
		t.Fatalf("healthz = %d", code)
	}
	if code, _ := get("/readyz"); code != 200 {
		t.Fatalf("readyz with no checks = %d", code)
	}
	h.Register("sync", func(context.Context) error { return errors.New("never synced") })
	code, body := get("/readyz")
	if code != 503 || !strings.Contains(body, "never synced") {
		t.Fatalf("readyz = %d %s", code, body)
	}
	if _, body := get("/metrics"); !strings.Contains(body, "kith_tasks_total") {
		t.Fatalf("metrics missing kith_tasks_total")
	}
}
