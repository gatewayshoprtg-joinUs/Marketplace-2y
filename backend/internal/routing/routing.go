// Package routing menghitung jarak pengantaran toko -> pembeli.
package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"time"
)

// Provider mengembalikan jarak tempuh jalan (km). nil berarti tidak dikonfigurasi.
type Provider interface {
	DrivingKm(ctx context.Context, fromLat, fromLng, toLat, toLng float64) (float64, error)
}

func New(provider, baseURL string, log *slog.Logger) Provider {
	switch provider {
	case "", "unconfigured":
		return nil
	case "osrm":
		if baseURL == "" {
			log.Warn("ROUTING_PROVIDER=osrm tetapi ROUTING_BASE_URL kosong; memakai jarak garis lurus")
			return nil
		}
		return &osrm{base: baseURL, client: &http.Client{Timeout: 4 * time.Second}}
	default:
		log.Warn("provider rute belum diimplementasikan; memakai jarak garis lurus", "provider", provider)
		return nil
	}
}

type osrm struct {
	base   string
	client *http.Client
}

func (o *osrm) DrivingKm(ctx context.Context, fromLat, fromLng, toLat, toLng float64) (float64, error) {
	u := fmt.Sprintf("%s/route/v1/driving/%.6f,%.6f;%.6f,%.6f?overview=false", o.base, fromLng, fromLat, toLng, toLat)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("osrm status %d", resp.StatusCode)
	}
	var out struct {
		Code   string `json:"code"`
		Routes []struct {
			Distance float64 `json:"distance"`
		} `json:"routes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return 0, err
	}
	if out.Code != "Ok" || len(out.Routes) == 0 {
		return 0, fmt.Errorf("osrm code %q", out.Code)
	}
	return out.Routes[0].Distance / 1000, nil
}

// Haversine menghitung jarak garis lurus (km).
func Haversine(lat1, lon1, lat2, lon2 float64) float64 {
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	dLat := rad(lat2 - lat1)
	dLon := rad(lon2 - lon1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(rad(lat1))*math.Cos(rad(lat2))*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 6371 * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}
