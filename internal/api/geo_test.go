package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dvorinka/kern/internal/config"
)

func TestGeoReverseIsOptIn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("lat") != "50.08" || r.URL.Query().Get("lon") != "14.46" {
			t.Fatalf("upstream got lat=%q lon=%q", r.URL.Query().Get("lat"), r.URL.Query().Get("lon"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"address": map[string]string{"city": "Prague", "country": "Czechia"}})
	}))
	defer upstream.Close()

	s := &Server{Cfg: &config.Config{}}
	r := gin.New()
	r.GET("/geo/reverse", s.geoReverse)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/geo/reverse?lat=50.08&lon=14.46", nil))
	if w.Code != http.StatusOK || calls.Load() != 0 {
		t.Fatalf("disabled geocode: code=%d calls=%d body=%s", w.Code, calls.Load(), w.Body)
	}
	if strings.Contains(w.Body.String(), "Prague") {
		t.Fatalf("disabled geocode returned upstream data: %s", w.Body)
	}

	s.Cfg.GeocodeURL = upstream.URL + "/reverse?lat={lat}&lon={lon}"
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/geo/reverse?lat=50.08&lon=14.46", nil))
	if w.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("enabled geocode: code=%d calls=%d body=%s", w.Code, calls.Load(), w.Body)
	}
	if !strings.Contains(w.Body.String(), "Prague") {
		t.Fatalf("enabled geocode missing upstream data: %s", w.Body)
	}
}

func TestGeoAutoIsRejectedWhenGeoOff(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{Cfg: &config.Config{}}
	r := gin.New()
	r.PATCH("/runners/:id/geo", s.patchRunnerGeo)
	req := httptest.NewRequest(http.MethodPatch, "/runners/11111111-1111-1111-1111-111111111111/geo",
		strings.NewReader(`{"auto":true}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "geo_disabled") {
		t.Fatalf("auto geo with Geo off = %d %s, want 409 geo_disabled", w.Code, w.Body)
	}
}
