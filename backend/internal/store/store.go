// Package store membungkus koneksi Postgres Supabase.
// Query atas nama pengguna dijalankan dengan role `authenticated` + klaim JWT,
// sehingga RLS dan auth.uid() di database tetap berlaku (backend tidak bypass RLS).
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"pasarlokal/backend/internal/auth"
)

type Store struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	// Aman untuk Supabase pooler mode transaction (tanpa prepared statement).
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.MaxConns = 10
	cfg.MaxConnLifetime = 30 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// WithUser menjalankan fn dalam transaksi sebagai pengguna terautentikasi.
func (s *Store) WithUser(ctx context.Context, c *auth.Claims, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx,
		`select set_config('request.jwt.claims', $1, true),
		        set_config('request.jwt.claim.sub', $2, true),
		        set_config('role', 'authenticated', true)`,
		c.JSON(), c.Sub)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type Settings struct {
	Lat      *float64
	Lng      *float64
	RadiusKm float64
}

func (s *Store) Settings(ctx context.Context) (*Settings, error) {
	var st Settings
	var radius *float64
	err := s.pool.QueryRow(ctx,
		`select latitude, longitude, service_radius_km::float8 from public.store_settings where id = 1`,
	).Scan(&st.Lat, &st.Lng, &radius)
	if err != nil {
		return nil, err
	}
	if radius != nil {
		st.RadiusKm = *radius
	}
	return &st, nil
}

func (s *Store) IsAdmin(ctx context.Context, sub string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx,
		`select exists(select 1 from public.profiles where id = $1::uuid and role = 'admin')`, sub,
	).Scan(&ok)
	return ok, err
}

// BusinessMessage mengambil pesan `raise exception` dari fungsi database (mis. stok tidak cukup).
func BusinessMessage(err error) (string, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "P0001" {
		return pe.Message, true
	}
	return "", false
}

func IsPermissionDenied(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "42501"
}
