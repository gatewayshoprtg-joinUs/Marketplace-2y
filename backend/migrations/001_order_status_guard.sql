-- Integritas status pesanan (sudah diuji sintaksnya dengan BEGIN/ROLLBACK di project rmstore; BELUM diterapkan).
--
-- Masalah: admin boleh UPDATE orders.status langsung (column grant: status, tracking_number).
-- Mengubah status ke 'dibatalkan' lewat UPDATE langsung TIDAK mengembalikan stok
-- (hanya fungsi cancel_order yang me-restok), dan transisi status tidak dibatasi.
--
-- Guard ini hanya berlaku untuk role authenticated/anon (klien langsung / backend Go yang memakai
-- SET ROLE authenticated). cancel_order berjalan sebagai SECURITY DEFINER sehingga tidak terpengaruh.
--
-- Prasyarat: frontend sudah memakai src/lib/backendAdapter.ts (pembatalan admin -> cancel_order).

create or replace function public.guard_order_status_change()
returns trigger language plpgsql set search_path = public as $$
begin
  if current_user in ('authenticated','anon') and new.status is distinct from old.status then
    if new.status = 'dibatalkan' then
      raise exception 'Gunakan pembatalan pesanan (cancel_order) agar stok dikembalikan' using errcode = 'P0001';
    end if;
    if not (
      (old.status = 'baru' and new.status in ('dikonfirmasi','diantar','selesai')) or
      (old.status = 'dikonfirmasi' and new.status in ('diantar','selesai')) or
      (old.status = 'diantar' and new.status = 'selesai')
    ) then
      raise exception 'Perubahan status % ke % tidak diizinkan', old.status, new.status using errcode = 'P0001';
    end if;
  end if;
  return new;
end $$;

drop trigger if exists trg_orders_guard_status on public.orders;
create trigger trg_orders_guard_status
  before update of status on public.orders
  for each row execute function public.guard_order_status_change();
