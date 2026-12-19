// Tiny typed REST client for the gRPC-Gateway HTTP/JSON surface.
//
// All requests use credentials: 'include' so the access_token cookie travels
// automatically. On 401 we transparently call /v1/auth/refresh once and retry.
// A second 401 throws an UnauthenticatedError which the auth store turns into
// a redirect to /login.
//
// The refresh-on-401 dance is skipped for /v1/auth/refresh and /v1/auth/login
// themselves (avoids recursion + a doomed retry on bad creds), but is still
// applied to /v1/auth/me — that's the call that wakes the SPA up after the
// 15-minute access token has expired.

export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string) {
    super(message);
  }
}

export class UnauthenticatedError extends ApiError {
  constructor(message = 'unauthenticated') {
    super(401, 'UNAUTHENTICATED', message);
  }
}

let refreshing: Promise<boolean> | null = null;

async function refreshOnce(): Promise<boolean> {
  if (!refreshing) {
    refreshing = (async () => {
      const res = await fetch('/v1/auth/refresh', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: '{}'
      });
      return res.ok;
    })().finally(() => {
      // Allow a fresh refresh attempt next time.
      setTimeout(() => (refreshing = null), 0);
    });
  }
  return refreshing;
}

interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'DELETE';
  body?: unknown;
  // If true, never attempt a refresh on 401. Used by /v1/auth/* itself.
  skipAuthRefresh?: boolean;
}

// --- Deploy self-heal ---
// The server stamps responses with its build ID (webfs.BuildID via
// -ldflags). If it differs from this page's build, a deploy happened under
// us: re-arm the controllerchange reload (see +layout.svelte) and force a
// service-worker update check so the page upgrades now instead of lingering
// on the old shell.
let buildMismatchHandled = false;
function checkBuildStamp(res: Response) {
  if (buildMismatchHandled) return;
  let serverBuild: string | null = null;
  try {
    serverBuild = res.headers.get('X-Build-Id');
  } catch {
    return;
  }
  if (!serverBuild || serverBuild === __BUILD_ID__) return;
  buildMismatchHandled = true;
  try {
    sessionStorage.removeItem(`sw-reloaded-${__BUILD_ID__}`);
  } catch {
    // private mode etc. — the reload guard just won't persist
  }
  navigator.serviceWorker?.getRegistration?.().then((r) => r?.update().catch(() => {}));
}

export async function api<T>(path: string, opts: RequestOptions = {}): Promise<T> {
  const init: RequestInit = {
    method: opts.method ?? 'GET',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' }
  };
  if (opts.body !== undefined) {
    init.body = JSON.stringify(opts.body);
  }

  let res = await fetch(path, init);

  const isRefreshOrLogin = path === '/v1/auth/refresh' || path === '/v1/auth/login';
  if (res.status === 401 && !opts.skipAuthRefresh && !isRefreshOrLogin) {
    const ok = await refreshOnce();
    if (ok) {
      res = await fetch(path, init);
    }
  }

  if (res.status === 401) {
    throw new UnauthenticatedError();
  }

  if (!res.ok) {
    let body: { code?: string; message?: string } = {};
    try {
      body = await res.json();
    } catch {
      // ignore body parse errors
    }
    throw new ApiError(res.status, body.code ?? 'UNKNOWN', body.message ?? res.statusText);
  }

  checkBuildStamp(res);

  if (res.status === 204) {
    return undefined as T;
  }
  return (await res.json()) as T;
}
