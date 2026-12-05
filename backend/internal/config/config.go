package config

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Port               string
	Env                string
	DatabaseURL        string
	SupabaseURL        string
	JWTSecret          string
	AdminEmail         string
	CORSOrigins        []string
	RoutingProvider    string
	RoutingBaseURL     string
	RoutingAPIKey      string
	RateLimitPublicRPM int
	RateLimitOrderRPM  int
	TrustProxy         bool
}

func Load() (*Config, error) {
	c := &Config{
		Port:               get("PORT", "8080"),
		Env:                get("APP_ENV", "development"),
		DatabaseURL:        strings.TrimSpace(os.Getenv("DATABASE_URL")),
		SupabaseURL:        strings.TrimRight(strings.TrimSpace(os.Getenv("SUPABASE_URL")), "/"),
		JWTSecret:          os.Getenv("SUPABASE_JWT_SECRET"),
		AdminEmail:         strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_EMAIL"))),
		RoutingProvider:    strings.ToLower(get("ROUTING_PROVIDER", "unconfigured")),
		RoutingBaseURL:     strings.TrimRight(strings.TrimSpace(os.Getenv("ROUTING_BASE_URL")), "/"),
		RoutingAPIKey:      os.Getenv("ROUTING_API_KEY"),
		RateLimitPublicRPM: atoi("RATE_LIMIT_PUBLIC_RPM", 120),
		RateLimitOrderRPM:  atoi("RATE_LIMIT_ORDER_RPM", 20),
		TrustProxy:         strings.EqualFold(os.Getenv("TRUST_PROXY"), "true"),
	}

	if c.DatabaseURL == "" {
		return nil, errors.New("DATABASE_URL wajib diisi")
	}
	if !strings.HasPrefix(c.SupabaseURL, "https://") && !strings.HasPrefix(c.SupabaseURL, "http://localhost") {
		return nil, errors.New("SUPABASE_URL wajib diisi dengan format https://<ref>.supabase.co")
	}
	for _, o := range strings.Split(os.Getenv("CORS_ALLOWED_ORIGINS"), ",") {
		o = strings.TrimRight(strings.TrimSpace(o), "/")
		if o == "" {
			continue
		}
		if o == "*" {
			return nil, errors.New("CORS_ALLOWED_ORIGINS tidak boleh memakai *")
		}
		c.CORSOrigins = append(c.CORSOrigins, o)
	}
	if len(c.CORSOrigins) == 0 {
		return nil, errors.New("CORS_ALLOWED_ORIGINS wajib diisi")
	}
	return c, nil
}

func get(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func atoi(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}
