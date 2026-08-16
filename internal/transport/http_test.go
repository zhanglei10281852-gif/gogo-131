package transport

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coldchain/reefer-scheduler/internal/domain"
	"github.com/coldchain/reefer-scheduler/internal/service"
	"github.com/coldchain/reefer-scheduler/internal/store"
)

func newTestServer(t *testing.T) (*httptest.Server, *service.BookingService) {
	t.Helper()
	st := store.New("")
	clk := service.SystemClock{}
	booking := service.NewBookingService(st, service.ConfigView{DefaultTolerance: 2.0}, clk)
	monitor := service.NewMonitorService(st, service.MonitorConfig{DefaultTolerance: 2, SafetyTempThreshold: 2, CurveInterval: time.Hour}, clk)
	scheduler := service.NewSchedulerService(st, booking, service.SchedulerConfig{CustomsDeadline: 24 * time.Hour, PortChangeWindow: 30 * time.Minute}, clk)
	api := NewAPI(booking, monitor, scheduler, st)
	return httptest.NewServer(api.Routes()), booking
}

func do(t *testing.T, s *httptest.Server, method, path string, body any) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}
	req, err := http.NewRequest(method, s.URL+path, &buf)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	return resp
}

func mustDecode(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

func TestHTTPCreateAndAdvance(t *testing.T) {
	srv, _ := newTestServer(t)
	defer srv.Close()

	if resp := do(t, srv, "POST", "/api/slots", map[string]any{"cabin_id": "C1", "count": 4, "capacity": 1}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("seed slots: %d", resp.StatusCode)
	}

	bookingBody := map[string]any{
		"customer_id":     "cust-1",
		"idempotency_key": "k1",
		"departure_at":    "2026-09-01T00:00:00Z",
		"cargos": []map[string]any{
			{"id": "c1", "type": "power_battery", "target_temp_c": 5, "tolerance_c": 2, "pieces": 1, "volume_m3": 1},
		},
	}
	resp := do(t, srv, "POST", "/api/bookings", bookingBody)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create booking: %d", resp.StatusCode)
	}
	var bk domain.BookingOrder
	mustDecode(t, resp, &bk)
	if bk.State != domain.StateBooked {
		t.Fatalf("expected booked, got %s", bk.State)
	}

	for _, step := range []struct {
		path string
		want domain.WorkflowState
	}{
		{"/temp-plan", domain.StateTempPlanConfirmed},
		{"/customs", domain.StateCustomsReturned},
		{"/lash", domain.StateLashed},
		{"/deliver", domain.StateDelivered},
	} {
		r := do(t, srv, "POST", "/api/bookings/"+bk.ID+step.path, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("step %s: %d", step.path, r.StatusCode)
		}
		var got domain.BookingOrder
		mustDecode(t, r, &got)
		if got.State != step.want {
			t.Fatalf("step %s: expected %s got %s", step.path, step.want, got.State)
		}
	}
}

func TestHTTPConflictWaitlist(t *testing.T) {
	srv, _ := newTestServer(t)
	defer srv.Close()
	do(t, srv, "POST", "/api/slots", map[string]any{"cabin_id": "C1", "count": 1, "capacity": 1})

	mk := func(lockAt string) map[string]any {
		return map[string]any{
			"customer_id": "cust",
			"lock_at":     lockAt,
			"cargos": []map[string]any{
				{"id": "c1", "type": "power_battery", "target_temp_c": 5, "tolerance_c": 2, "pieces": 1, "volume_m3": 1},
			},
		}
	}
	r1 := do(t, srv, "POST", "/api/bookings", mk("2026-08-01T12:00:00Z"))
	if r1.StatusCode != http.StatusCreated {
		t.Fatalf("winner: %d", r1.StatusCode)
	}
	r2 := do(t, srv, "POST", "/api/bookings", mk("2026-08-01T12:00:10Z"))
	if r2.StatusCode != http.StatusAccepted {
		t.Fatalf("loser should be 202 Accepted, got %d", r2.StatusCode)
	}
	var loser domain.BookingOrder
	mustDecode(t, r2, &loser)
	if !loser.Waitlisted {
		t.Fatal("loser should be waitlisted")
	}

	wl := do(t, srv, "GET", "/api/waitlist", nil)
	var wlResp struct {
		Waitlist []domain.WaitlistEntry `json:"waitlist"`
	}
	mustDecode(t, wl, &wlResp)
	if len(wlResp.Waitlist) == 0 {
		t.Fatal("waitlist should contain the loser")
	}

	al := do(t, srv, "GET", "/api/alarms", nil)
	var alResp struct {
		Alarms []domain.Alarm `json:"alarms"`
	}
	mustDecode(t, al, &alResp)
	found := false
	for _, a := range alResp.Alarms {
		if a.Kind == domain.AlarmConflict {
			found = true
		}
	}
	if !found {
		t.Fatal("expected a conflict alarm")
	}
}

func TestHTTPErrors(t *testing.T) {
	srv, _ := newTestServer(t)
	defer srv.Close()
	do(t, srv, "POST", "/api/slots", map[string]any{"cabin_id": "C1", "count": 4, "capacity": 1})

	t.Run("missing booking is 404", func(t *testing.T) {
		r := do(t, srv, "GET", "/api/bookings/nope", nil)
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", r.StatusCode)
		}
	})
	t.Run("battery+PV order is 422", func(t *testing.T) {
		body := map[string]any{
			"customer_id": "cust",
			"cargos": []map[string]any{
				{"id": "c1", "type": "power_battery", "target_temp_c": 5, "tolerance_c": 2, "pieces": 1, "volume_m3": 1},
				{"id": "c2", "type": "pv_module", "target_temp_c": 25, "tolerance_c": 2, "pieces": 1, "volume_m3": 1},
			},
		}
		r := do(t, srv, "POST", "/api/bookings", body)
		if r.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422, got %d", r.StatusCode)
		}
	})
	t.Run("invalid transition is 409", func(t *testing.T) {
		body := map[string]any{
			"customer_id": "cust",
			"cargos": []map[string]any{
				{"id": "c1", "type": "power_battery", "target_temp_c": 5, "tolerance_c": 2, "pieces": 1, "volume_m3": 1},
			},
		}
		r := do(t, srv, "POST", "/api/bookings", body)
		var bk domain.BookingOrder
		mustDecode(t, r, &bk)
		// Deliver before lashing should be rejected.
		bad := do(t, srv, "POST", "/api/bookings/"+bk.ID+"/deliver", nil)
		if bad.StatusCode != http.StatusConflict {
			t.Fatalf("expected 409, got %d", bad.StatusCode)
		}
	})
}
