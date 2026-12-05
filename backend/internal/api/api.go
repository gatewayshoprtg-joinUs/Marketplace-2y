// Package api berisi endpoint HTTP backend.
//
// Pembagian tugas: frontend tetap membaca katalog langsung dari Supabase (RLS),
// sedangkan operasi yang butuh validasi/perhitungan server lewat backend ini:
// buat pesanan (ongkir + jarak rute), batalkan pesanan, ubah status (admin), dan dashboard.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"pasarlokal/backend/internal/auth"
	"pasarlokal/backend/internal/config"
	"pasarlokal/backend/internal/httpx"
	"pasarlokal/backend/internal/routing"
	"pasarlokal/backend/internal/store"
)

type Server struct {
	cfg      *config.Config
	store    *store.Store
	verifier *auth.Verifier
	router   routing.Provider
	log      *slog.Logger
}

func New(cfg *config.Config, st *store.Store, v *auth.Verifier, rt routing.Provider, log *slog.Logger) *Server {
	return &Server{cfg: cfg, store: st, verifier: v, router: rt, log: log}
}

type ctxKey struct{}

func claimsFrom(ctx context.Context) *auth.Claims {
	c, _ := ctx.Value(ctxKey{}).(*auth.Claims)
	return c
}

func (s *Server) Handler(ctx context.Context) http.Handler {
	pub := httpx.NewLimiter(ctx, s.cfg.RateLimitPublicRPM)
	ord := httpx.NewLimiter(ctx, s.cfg.RateLimitOrderRPM)
	ip := func(r *http.Request) string { return httpx.ClientIP(r, s.cfg.TrustProxy) }

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.Handle("POST /api/v1/orders", ord.Middleware(ip)(s.requireAuth(http.HandlerFunc(s.createOrder))))
	mux.Handle("POST /api/v1/orders/{id}/cancel", ord.Middleware(ip)(s.requireAuth(http.HandlerFunc(s.cancelOrder))))
	mux.Handle("PATCH /api/v1/admin/orders/{id}/status", s.requireAuth(s.requireAdmin(http.HandlerFunc(s.adminOrderStatus))))
	mux.Handle("GET /api/v1/admin/dashboard", s.requireAuth(s.requireAdmin(http.HandlerFunc(s.adminDashboard))))

	return httpx.Chain(mux,
		httpx.Recover(s.log),
		httpx.SecureHeaders(),
		httpx.RequestLog(s.log),
		httpx.CORS(s.cfg.CORSOrigins),
		pub.Middleware(ip),
	)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		httpx.Error(w, http.StatusServiceUnavailable, "database tidak tersedia")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---------------------------------------------------------------- auth

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		h := r.Header.Get("Authorization")
		if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
			httpx.Error(w, http.StatusUnauthorized, "Silakan masuk terlebih dahulu untuk melanjutkan.")
			return
		}
		c, err := s.verifier.Verify(strings.TrimSpace(h[len(prefix):]))
		if err != nil {
			httpx.Error(w, http.StatusUnauthorized, "Sesi masuk tidak valid atau telah berakhir. Silakan masuk kembali.")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, c)))
	})
}

func (s *Server) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := claimsFrom(r.Context())
		if s.cfg.AdminEmail != "" && c.Email != s.cfg.AdminEmail {
			httpx.Error(w, http.StatusForbidden, "Akses khusus admin.")
			return
		}
		ok, err := s.store.IsAdmin(r.Context(), c.Sub)
		if err != nil {
			s.log.Error("cek admin gagal", "err", err)
			httpx.Error(w, http.StatusInternalServerError, "Gagal memeriksa hak akses.")
			return
		}
		if !ok {
			httpx.Error(w, http.StatusForbidden, "Akses khusus admin.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) fail(w http.ResponseWriter, err error, fallback string) {
	if msg, ok := store.BusinessMessage(err); ok {
		status := http.StatusBadRequest
		switch {
		case strings.Contains(msg, "Harus login"):
			status = http.StatusUnauthorized
		case strings.Contains(msg, "tidak bisa dibatalkan"), strings.Contains(msg, "tidak diizinkan"):
			status = http.StatusConflict
		}
		httpx.Error(w, status, msg)
		return
	}
	if store.IsPermissionDenied(err) {
		httpx.Error(w, http.StatusForbidden, "Akses ditolak.")
		return
	}
	s.log.Error("permintaan gagal", "err", err)
	httpx.Error(w, http.StatusInternalServerError, fallback)
}

// ---------------------------------------------------------------- buat pesanan

var (
	uuidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	phoneRe  = regexp.MustCompile(`^(\+62|62|0)8\d{7,12}$`)
	postalRe = regexp.MustCompile(`^\d{5}$`)
	phoneFmt = strings.NewReplacer(" ", "", "(", "", ")", "", ".", "", "-", "")
)

type orderItem struct {
	ProductID   string `json:"product_id"`
	VariantID   string `json:"variant_id,omitempty"`
	VariantName string `json:"variant_name,omitempty"`
	Quantity    int    `json:"quantity"`
}

type orderAddress struct {
	RecipientName string   `json:"recipient_name"`
	Phone         string   `json:"phone"`
	Province      string   `json:"province"`
	City          string   `json:"city"`
	District      string   `json:"district"`
	PostalCode    string   `json:"postal_code"`
	AddressDetail string   `json:"address_detail"`
	Latitude      *float64 `json:"latitude"`
	Longitude     *float64 `json:"longitude"`
}

type createOrderIn struct {
	SellerID    string       `json:"seller_id"`
	Items       []orderItem  `json:"items"`
	Address     orderAddress `json:"address"`
	CourierNote string       `json:"courier_note"`
}

func runes(s string) int { return utf8.RuneCountInString(s) }

func validateOrder(in *createOrderIn) string {
	in.SellerID = strings.TrimSpace(in.SellerID)
	if !uuidRe.MatchString(in.SellerID) {
		return "Penjual produk tidak valid."
	}
	if n := len(in.Items); n == 0 || n > 50 {
		return "Keranjang belanja kosong atau terlalu besar."
	}
	for i := range in.Items {
		it := &in.Items[i]
		it.ProductID = strings.TrimSpace(it.ProductID)
		it.VariantID = strings.TrimSpace(it.VariantID)
		it.VariantName = strings.TrimSpace(it.VariantName)
		if !uuidRe.MatchString(it.ProductID) {
			return "Produk tidak valid."
		}
		if it.Quantity < 1 || it.Quantity > 1000 {
			return "Jumlah barang tidak valid."
		}
		if runes(it.VariantID) > 100 || runes(it.VariantName) > 100 {
			return "Varian tidak valid."
		}
	}

	a := &in.Address
	a.RecipientName = strings.TrimSpace(a.RecipientName)
	a.Phone = phoneFmt.Replace(strings.TrimSpace(a.Phone))
	a.Province = strings.TrimSpace(a.Province)
	a.City = strings.TrimSpace(a.City)
	a.District = strings.TrimSpace(a.District)
	a.PostalCode = strings.TrimSpace(a.PostalCode)
	a.AddressDetail = strings.TrimSpace(a.AddressDetail)
	in.CourierNote = strings.TrimSpace(in.CourierNote)

	if n := runes(a.RecipientName); n < 2 || n > 100 {
		return "Nama penerima minimal 2 karakter."
	}
	if !phoneRe.MatchString(a.Phone) {
		return "Nomor telepon tidak valid. Contoh: 081234567890."
	}
	if a.Province == "" || a.City == "" || a.District == "" || a.AddressDetail == "" ||
		runes(a.Province) > 100 || runes(a.City) > 100 || runes(a.District) > 100 || runes(a.AddressDetail) > 500 {
		return "Lengkapi provinsi, kota/kabupaten, kecamatan, dan detail alamat pengiriman."
	}
	if !postalRe.MatchString(a.PostalCode) {
		return "Kode pos harus terdiri dari 5 digit angka."
	}
	if runes(in.CourierNote) > 300 {
		return "Catatan maksimal 300 karakter."
	}

	if (a.Latitude == nil) != (a.Longitude == nil) {
		a.Latitude, a.Longitude = nil, nil
	}
	if a.Latitude != nil {
		if *a.Latitude < -90 || *a.Latitude > 90 || *a.Longitude < -180 || *a.Longitude > 180 {
			return "Koordinat lokasi tidak valid."
		}
	}
	return ""
}

// quote menghitung jarak (km) & status ongkir. Jarak final tetap dihitung ulang di fungsi
// database create_order (batas bawah = garis lurus), jadi klien tidak bisa menekan ongkir.
func (s *Server) quote(ctx context.Context, st *store.Settings, lat, lng *float64) (*float64, string) {
	if st.Lat == nil || st.Lng == nil || lat == nil || lng == nil {
		return nil, "pending_confirmation"
	}
	straight := routing.Haversine(*st.Lat, *st.Lng, *lat, *lng)
	dist := straight
	if s.router != nil {
		rc, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if km, err := s.router.DrivingKm(rc, *st.Lat, *st.Lng, *lat, *lng); err == nil {
			dist = math.Max(km, straight)
		} else {
			s.log.Warn("routing gagal, memakai jarak garis lurus", "err", err)
		}
	}
	dist = math.Round(dist*100) / 100
	status := "calculated"
	if st.RadiusKm > 0 && dist > st.RadiusKm {
		status = "pending_confirmation" // di luar radius layanan: ongkir perlu dikonfirmasi penjual
	}
	return &dist, status
}

func (s *Server) createOrder(w http.ResponseWriter, r *http.Request) {
	var in createOrderIn
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "Format permintaan tidak valid.")
		return
	}
	if msg := validateOrder(&in); msg != "" {
		httpx.Error(w, http.StatusBadRequest, msg)
		return
	}
	c := claimsFrom(r.Context())

	st, err := s.store.Settings(r.Context())
	if err != nil {
		s.log.Warn("gagal membaca store_settings", "err", err)
		st = &store.Settings{}
	}
	routeKm, shipStatus := s.quote(r.Context(), st, in.Address.Latitude, in.Address.Longitude)

	a := in.Address
	addr := map[string]any{
		"recipient_name": a.RecipientName, "recipient_phone": a.Phone, "phone": a.Phone,
		"province": a.Province, "city": a.City, "regency": a.City, "district": a.District,
		"postal_code": a.PostalCode, "address_detail": a.AddressDetail, "street_address": a.AddressDetail,
	}
	if a.Latitude != nil && a.Longitude != nil {
		addr["latitude"] = *a.Latitude
		addr["longitude"] = *a.Longitude
	}
	itemsJSON, _ := json.Marshal(in.Items)
	addrJSON, _ := json.Marshal(addr)

	var orderID string
	err = s.store.WithUser(r.Context(), c, func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(),
			`select public.create_order($1::uuid, $2::jsonb, $3::jsonb, $4::text, null::bigint, $5::numeric, $6::text)::text`,
			in.SellerID, string(itemsJSON), string(addrJSON), in.CourierNote, routeKm, shipStatus,
		).Scan(&orderID)
	})
	if err != nil {
		s.fail(w, err, "Gagal membuat pesanan COD.")
		return
	}
	httpx.JSON(w, http.StatusCreated, map[string]any{
		"order_id": orderID, "shipping_status": shipStatus, "route_distance_km": routeKm,
	})
}

// ---------------------------------------------------------------- batalkan pesanan

func (s *Server) cancelOrder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		httpx.Error(w, http.StatusBadRequest, "ID pesanan tidak valid.")
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	_ = httpx.DecodeJSON(w, r, &in)
	in.Reason = strings.TrimSpace(in.Reason)
	if runes(in.Reason) > 300 {
		httpx.Error(w, http.StatusBadRequest, "Alasan maksimal 300 karakter.")
		return
	}
	var reason *string
	if in.Reason != "" {
		reason = &in.Reason
	}

	err := s.store.WithUser(r.Context(), claimsFrom(r.Context()), func(tx pgx.Tx) error {
		_, e := tx.Exec(r.Context(), `select public.cancel_order($1::uuid, $2::text)`, id, reason)
		return e
	})
	if err != nil {
		s.fail(w, err, "Gagal membatalkan pesanan.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------- admin: ubah status

// Maju saja (boleh melompati tahap); batal hanya dari baru/dikonfirmasi; selesai & dibatalkan final.
var statusRank = map[string]int{"baru": 0, "dikonfirmasi": 1, "diantar": 2, "selesai": 3}

func transitionAllowed(from, to string) bool {
	if from == to {
		return true
	}
	if to == "dibatalkan" {
		return from == "baru" || from == "dikonfirmasi"
	}
	fr, ok1 := statusRank[from]
	tr, ok2 := statusRank[to]
	return ok1 && ok2 && tr > fr
}

func (s *Server) adminOrderStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		httpx.Error(w, http.StatusBadRequest, "ID pesanan tidak valid.")
		return
	}
	var in struct {
		Status         string          `json:"status"`
		TrackingNumber json.RawMessage `json:"tracking_number"`
		Reason         string          `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		httpx.Error(w, http.StatusBadRequest, "Format permintaan tidak valid.")
		return
	}
	in.Status = strings.TrimSpace(in.Status)
	if _, ok := statusRank[in.Status]; !ok && in.Status != "dibatalkan" {
		httpx.Error(w, http.StatusBadRequest, "Status pesanan tidak valid.")
		return
	}

	setTracking := len(in.TrackingNumber) > 0
	var tracking *string
	if setTracking && string(in.TrackingNumber) != "null" {
		var t string
		if err := json.Unmarshal(in.TrackingNumber, &t); err != nil {
			httpx.Error(w, http.StatusBadRequest, "Nomor resi tidak valid.")
			return
		}
		t = strings.TrimSpace(t)
		if runes(t) > 64 {
			httpx.Error(w, http.StatusBadRequest, "Nomor resi maksimal 64 karakter.")
			return
		}
		if t != "" {
			tracking = &t
		}
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if runes(in.Reason) > 300 {
		httpx.Error(w, http.StatusBadRequest, "Alasan maksimal 300 karakter.")
		return
	}
	var reason *string
	if in.Reason != "" {
		reason = &in.Reason
	}

	var orderNumber string
	err := s.store.WithUser(r.Context(), claimsFrom(r.Context()), func(tx pgx.Tx) error {
		ctx := r.Context()
		var cur string
		if err := tx.QueryRow(ctx,
			`select status, coalesce(order_number, '') from public.orders where id = $1::uuid for update`, id,
		).Scan(&cur, &orderNumber); err != nil {
			return err
		}
		if !transitionAllowed(cur, in.Status) {
			return &transitionError{from: cur, to: in.Status}
		}
		if in.Status == "dibatalkan" && cur != "dibatalkan" {
			// Wajib lewat cancel_order agar stok (termasuk stok varian) dikembalikan.
			_, err := tx.Exec(ctx, `select public.cancel_order($1::uuid, $2::text)`, id, reason)
			return err
		}
		_, err := tx.Exec(ctx,
			`update public.orders
			    set status = $2,
			        tracking_number = case when $3::boolean then $4::text else tracking_number end
			  where id = $1::uuid`,
			id, in.Status, setTracking, tracking)
		return err
	})

	var te *transitionError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		httpx.Error(w, http.StatusNotFound, "Pesanan tidak ditemukan.")
	case errors.As(err, &te):
		httpx.Error(w, http.StatusConflict, te.Error())
	case err != nil:
		s.fail(w, err, "Gagal memperbarui status pesanan.")
	default:
		httpx.JSON(w, http.StatusOK, map[string]any{"id": id, "order_number": orderNumber, "status": in.Status})
	}
}

type transitionError struct{ from, to string }

func (e *transitionError) Error() string {
	return "Status pesanan tidak dapat diubah dari " + e.from + " ke " + e.to + "."
}

// ---------------------------------------------------------------- admin: dashboard

type dashboardOut struct {
	PendingOrdersCount int64 `json:"pending_orders_count"`
	ActiveOrdersCount  int64 `json:"active_orders_count"`
	TodayOrdersCount   int64 `json:"today_orders_count"`
	UnreadChatsCount   int64 `json:"unread_chats_count"`
	CompletedSalesIDR  int64 `json:"completed_sales_idr"`
	CompletedProfitIDR int64 `json:"completed_profit_idr"`
	LowStockCount      int64 `json:"low_stock_count"`
}

func (s *Server) adminDashboard(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	wib := time.FixedZone("WIB", 7*60*60)
	now := time.Now().In(wib)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, wib).Format(time.RFC3339)

	var out dashboardOut
	err := s.store.WithUser(r.Context(), c, func(tx pgx.Tx) error {
		ctx := r.Context()
		var subtotal, cost int64
		if err := tx.QueryRow(ctx, `
			select
			  count(*) filter (where status = 'baru'),
			  count(*) filter (where status in ('dikonfirmasi','diantar')),
			  count(*) filter (where created_at >= $1::timestamptz),
			  coalesce(sum(total_cod_idr) filter (where status = 'selesai'), 0)::bigint,
			  coalesce(sum(subtotal_idr) filter (where status = 'selesai'), 0)::bigint
			from public.orders`, todayStart,
		).Scan(&out.PendingOrdersCount, &out.ActiveOrdersCount, &out.TodayOrdersCount, &out.CompletedSalesIDR, &subtotal); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			select coalesce(sum(coalesce(oi.cost_price_idr_snapshot, 0) * coalesce(oi.quantity, oi.qty)), 0)::bigint
			from public.order_items oi
			join public.orders o on o.id = oi.order_id
			where o.status = 'selesai'`,
		).Scan(&cost); err != nil {
			return err
		}
		out.CompletedProfitIDR = subtotal - cost

		if err := tx.QueryRow(ctx,
			`select coalesce(sum(unread_for_admin), 0)::bigint from public.chat_threads where unread_for_admin > 0`,
		).Scan(&out.UnreadChatsCount); err != nil {
			return err
		}
		return tx.QueryRow(ctx,
			`select count(*) from public.products where seller_id = $1::uuid and is_active and stock <= 5`, c.Sub,
		).Scan(&out.LowStockCount)
	})
	if err != nil {
		s.fail(w, err, "Gagal memuat ringkasan dashboard.")
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
