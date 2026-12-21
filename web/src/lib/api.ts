// Requests to the server that served this page (same origin, /api/...). Errors
// carry only a fixed description and the HTTP status; the response body is
// never read into an error or a log, except the plain-text reason this server
// gives for refusing a request: a 403's is compared with the server's own
// refusals of the tailnet login and the CSRF token, and any is kept for a
// request that asks for it (`withReason`), which the trading panel shows.
import { isNum, isRecord } from './guards.ts';
import type { Account, RatePoint } from './model.ts';

export const TIMEOUT_MS = 10_000;
const ACCOUNT_PATH = '/api/auth/me';
const CSRF_HEADER = 'X-CSRF-Token';
/** The server's reasons (internal/auth) for refusing a tailnet login and a CSRF token. */
const LOGIN_REFUSED = 'tailnet login not allowed';
const CSRF_REFUSED = 'missing or wrong CSRF token';

let deniedHandler: (() => void) | null = null;

/** Called when the server refuses this device's tailnet login. */
export function setDeniedHandler(handler: (() => void) | null): void {
  deniedHandler = handler;
}

/**
 * A non-2xx answer from the server. The message is fixed text; `reason` is the server's own plain-text
 * reason when the request asked for it (`withReason`), else null.
 */
export class ServerError extends Error {
  readonly status: number;
  readonly reason: string | null;

  constructor(status: number, reason: string | null = null) {
    super(`서버가 오류를 반환했습니다. (HTTP ${status})`);
    this.name = 'ServerError';
    this.status = status;
    this.reason = reason;
  }
}

/** The longest reason kept from a refusal; this server's own are one short line. */
const MAX_REASON = 200;

/** The plain-text body of a refusal (Go's http.Error), trimmed; null for any other body. */
async function reasonOf(response: Response): Promise<string | null> {
  if (!(response.headers.get('Content-Type') ?? '').startsWith('text/plain')) return null;
  try {
    const text = (await response.text()).trim();
    return text === '' ? null : text.slice(0, MAX_REASON);
  } catch {
    return null;
  }
}

const RETRY_DELAY_MS = 300;

/** A caller's own `init.signal` replaces the default timeout. */
function send(path: string, init: RequestInit): Promise<Response> {
  return fetch(path, { ...init, signal: init.signal ?? AbortSignal.timeout(TIMEOUT_MS), credentials: 'same-origin' });
}

/**
 * The CSRF token (GET /api/auth/me). The server refuses every write without it; it is kept in memory
 * only and fetched again after a reload, and once more when the server refused it (a restart changes it).
 */
let csrf: string | null = null;

async function csrfToken(): Promise<string> {
  if (csrf === null) await getAccount();
  return csrf ?? '';
}

function isRead(init: RequestInit): boolean {
  return init.method === undefined || init.method === 'GET' || init.method === 'HEAD';
}

/** `withReason` keeps the server's plain-text reason of a refusal on the ServerError. */
export async function request(path: string, init: RequestInit, withReason = false, retried = false): Promise<Response> {
  const read = isRead(init);
  let response: Response;
  try {
    const sent = read ? init : { ...init, headers: { ...(init.headers as Record<string, string> | undefined), [CSRF_HEADER]: await csrfToken() } };
    try {
      response = await send(path, sent);
    } catch (err) {
      // A read is safe to repeat once after a dropped connection; a timeout
      // is not retried and a write is never repeated.
      if (!read || (err instanceof Error && err.name === 'TimeoutError')) throw err;
      const delay = Promise.withResolvers<void>();
      setTimeout(delay.resolve, RETRY_DELAY_MS);
      await delay.promise;
      response = await send(path, sent);
    }
  } catch (err) {
    // The kind tells apart a timeout (TimeoutError), a cancelled request (AbortError) and a network failure (TypeError).
    throw new Error(`서버에 연결할 수 없습니다. (${err instanceof Error ? err.name : 'unknown'})`);
  }
  if (response.status === 403) {
    const reason = await reasonOf(response);
    if (reason === CSRF_REFUSED && !read && !retried) {
      // The server refused the token before acting: a write is safe to send again with a fresh one.
      csrf = null;
      return request(path, init, withReason, true);
    }
    if (reason === LOGIN_REFUSED) {
      csrf = null;
      deniedHandler?.();
    }
    throw new ServerError(response.status, withReason ? reason : null);
  }
  if (!response.ok) throw new ServerError(response.status, withReason ? await reasonOf(response) : null);
  return response;
}

export async function readJson(response: Response): Promise<unknown> {
  try {
    return await response.json();
  } catch {
    throw new Error('서버 응답을 해석할 수 없습니다.');
  }
}

export const BAD_SHAPE = '서버 응답의 형식이 올바르지 않습니다.';

export const JSON_HEADERS = { Accept: 'application/json' };
export const JSON_BODY_HEADERS = { Accept: 'application/json', 'Content-Type': 'application/json' };

// ---- account ----

export function isAccount(value: unknown): value is Account {
  return isRecord(value) && Number.isInteger(value.id) && typeof value.id === 'number' &&
    value.id > 0 && typeof value.email === 'string';
}

/** The account of this device's tailnet login, or null when the server refuses the login. Also learns the CSRF token. */
export async function getAccount(): Promise<Account | null> {
  let response: Response;
  try {
    response = await request(ACCOUNT_PATH, { headers: JSON_HEADERS });
  } catch (error) {
    if (error instanceof ServerError && error.status === 403) return null;
    throw error;
  }
  const body = await readJson(response);
  if (!isRecord(body) || !isAccount(body) || typeof body.csrf !== 'string') throw new Error(BAD_SHAPE);
  csrf = body.csrf;
  return { id: body.id, email: body.email };
}

// ---- Bank of Korea ECOS ----

const ECONOMY_NOT_CONFIGURED = '한국은행 ECOS API 키가 서버에 설정되지 않았습니다.';

function isRatePoint(v: unknown): v is RatePoint {
  return isRecord(v) && typeof v.date === 'string' && isNum(v.value);
}

/** GET /api/economy/usdkrw: ECOS daily won-dollar closing rates of about three months, oldest first. */
export async function getUsdKrwHistory(): Promise<RatePoint[]> {
  let response: Response;
  try {
    response = await request('/api/economy/usdkrw', { headers: JSON_HEADERS });
  } catch (error) {
    if (error instanceof ServerError && error.status === 503) throw new Error(ECONOMY_NOT_CONFIGURED);
    throw error;
  }
  const body = await readJson(response);
  if (!Array.isArray(body) || !body.every(isRatePoint)) throw new Error(BAD_SHAPE);
  return body.map(({ date, value }) => ({ date, value }));
}
