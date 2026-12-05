# Backend Go — Pasar Lokal

Backend ini melengkapi frontend (React/Vite buatan Google AI Studio) dan **tetap memakai Supabase** sebagai
sumber kebenaran: query atas nama pengguna dijalankan dengan `role authenticated` + klaim JWT
(`request.jwt.claims`), jadi RLS dan `auth.uid()` di database tetap berlaku.

## Endpoint

| Method | Path | Akses | Fungsi |
|---|---|---|---|
| GET | `/healthz` | publik | cek DB |
| POST | `/api/v1/orders` | login | validasi input, hitung jarak rute (OSRM/garis lurus), panggil `create_order` |
| POST | `/api/v1/orders/{id}/cancel` | login | `cancel_order` (restok otomatis) |
| PATCH | `/api/v1/admin/orders/{id}/status` | admin | ubah status + resi; pembatalan wajib via `cancel_order` |
| GET | `/api/v1/admin/dashboard` | admin | ringkasan; penjualan & laba dihitung atas SEMUA pesanan selesai |

## Menjalankan

```bash
cd backend
cp .env.example .env   # isi DATABASE_URL, SUPABASE_URL, CORS_ALLOWED_ORIGINS
go mod tidy            # membuat go.sum
set -a && . ./.env && set +a
go run ./cmd/server
```

Frontend: set `VITE_API_BASE_URL=http://localhost:8080` (lihat `.env.example` root).
Tanpa variabel ini frontend berjalan seperti sebelumnya (langsung ke Supabase).

## Catatan keamanan

- CORS memakai daftar origin eksak; `*` ditolak saat start.
- JWT diverifikasi: signature (JWKS ES256/RS256 atau HS256 legacy), `iss`, `aud`, `exp`; akun anonim ditolak.
- Hak admin diperiksa dari `profiles.role` di database (`ADMIN_EMAIL` hanya lapisan tambahan).
- Rate limit per IP in-memory (satu instance). Untuk banyak instance, pindahkan ke gateway/Redis.
- `TRUST_PROXY=true` hanya jika di belakang reverse proxy tepercaya.

## Belum dikerjakan

- Provider rute `openrouteservice` / `google_routes` (saat ini jatuh ke jarak garis lurus + peringatan log).
- Presence real-time (`server.ts`) masih di Node.
- Penutupan kebocoran harga modal (lihat deskripsi PR).
