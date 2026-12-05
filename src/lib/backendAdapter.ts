/**
 * Adapter frontend -> backend Go.
 *
 * Dipasang sekali di main.tsx. Hanya menimpa method yang butuh validasi server:
 *   - createOrder            -> POST  /api/v1/orders
 *   - adminUpdateOrderStatus -> PATCH /api/v1/admin/orders/:id/status
 *   - adminDashboard         -> GET   /api/v1/admin/dashboard
 * Method lain tetap membaca langsung dari Supabase (RLS).
 *
 * Tanpa VITE_API_BASE_URL perilaku lama dipertahankan, kecuali pembatalan oleh admin yang selalu
 * lewat RPC cancel_order (sebelumnya UPDATE status langsung tidak mengembalikan stok).
 */
import { apiClient, ApiError } from './apiClient';
import type { CreateOrderPayload } from './apiClient';
import { getSupabaseClient, translateSupabaseError } from './supabase';
import type { AdminDashboardSummary, Order, OrderStatus } from '../types/marketplace';

const BASE = String(import.meta.env.VITE_API_BASE_URL || '')
  .trim()
  .replace(/\/+$/, '');

export const isBackendConfigured = BASE.length > 0;

async function callBackend<T>(
  method: 'GET' | 'POST' | 'PATCH',
  path: string,
  body?: unknown
): Promise<T> {
  const { data } = await getSupabaseClient().auth.getSession();
  const token = data.session?.access_token;
  if (!token) {
    throw new ApiError(401, 'Silakan masuk terlebih dahulu untuk melanjutkan.');
  }

  let res: Response;
  try {
    res = await fetch(`${BASE}${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${token}`,
        ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}),
      },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new ApiError(503, 'Server tidak dapat dihubungi. Periksa koneksi lalu coba lagi.');
  }

  const payload = (await res.json().catch(() => null)) as { error?: string } | null;
  if (!res.ok) {
    throw new ApiError(res.status, payload?.error || 'Permintaan ke server gagal. Coba lagi.');
  }
  return payload as T;
}

async function loadAdminOrder(id: string): Promise<Order> {
  const sb = getSupabaseClient();
  const { data, error } = await sb
    .from('orders')
    .select('order_number')
    .eq('id', id)
    .single();
  if (error || !data?.order_number) {
    throw new ApiError(404, 'Pesanan tidak ditemukan.');
  }
  const res = await apiClient.adminListOrdersPage({
    page: 0,
    pageSize: 5,
    search: String(data.order_number),
  });
  const found = res.items.find((o) => o.id === id);
  if (!found) throw new ApiError(404, 'Pesanan tidak ditemukan.');
  return found;
}

let installed = false;

export function installBackendAdapter(): void {
  if (installed) return;
  installed = true;

  const originalUpdateStatus = apiClient.adminUpdateOrderStatus.bind(apiClient);
  const originalDashboard = apiClient.adminDashboard.bind(apiClient);

  if (isBackendConfigured) {
    apiClient.createOrder = async (payload: CreateOrderPayload): Promise<Order> => {
      const res = await callBackend<{ order_id: string }>('POST', '/api/v1/orders', {
        seller_id: payload.seller_id,
        items: payload.items.map((it) => ({
          product_id: it.product_id,
          variant_id: it.variant_id,
          variant_name: it.variant_name,
          quantity: it.quantity,
        })),
        address: payload.address,
        courier_note: payload.courier_note,
      });
      try {
        return await apiClient.getMyOrder(res.order_id);
      } catch {
        const latest = await apiClient.listMyOrders().catch(() => [] as Order[]);
        if (latest[0]) return latest[0];
        throw new ApiError(200, 'Pesanan berhasil dibuat, silakan periksa riwayat pesanan.');
      }
    };

    apiClient.adminDashboard = async (): Promise<AdminDashboardSummary> => {
      try {
        return await callBackend<AdminDashboardSummary>('GET', '/api/v1/admin/dashboard');
      } catch (err) {
        // Hanya baca: aman untuk fallback ke query langsung bila backend tidak terjangkau.
        if (err instanceof ApiError && err.status === 503) return originalDashboard();
        throw err;
      }
    };
  }

  apiClient.adminUpdateOrderStatus = async (
    id: string,
    status: OrderStatus,
    trackingNumber?: string | null
  ): Promise<Order> => {
    if (isBackendConfigured) {
      await callBackend('PATCH', `/api/v1/admin/orders/${encodeURIComponent(id)}/status`, {
        status,
        ...(trackingNumber !== undefined ? { tracking_number: trackingNumber } : {}),
      });
      return loadAdminOrder(id);
    }

    if (status === 'dibatalkan') {
      const { error } = await getSupabaseClient().rpc('cancel_order', {
        p_order_id: id,
        p_reason: null,
      });
      if (error) {
        throw new ApiError(
          400,
          translateSupabaseError(error, {
            preserveBusinessMessage: true,
            fallback: 'Gagal membatalkan pesanan.',
          })
        );
      }
      return loadAdminOrder(id);
    }

    return originalUpdateStatus(id, status, trackingNumber);
  };
}
