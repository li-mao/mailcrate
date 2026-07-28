export interface APIErrorPayload {
  code: string
  message: string
  request_id?: string
}

export class ApiError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
    public readonly requestID = '',
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

let unauthorizedHandler: (() => void) | undefined

export function setUnauthorizedHandler(handler: (() => void) | undefined): void {
  unauthorizedHandler = handler
}

function cookieValue(name: string): string {
  const prefix = `${name}=`
  const value = document.cookie.split(';').map((part) => part.trim()).find((part) => part.startsWith(prefix))
  return value ? decodeURIComponent(value.slice(prefix.length)) : ''
}

export async function apiRequest<T = void>(path: string, options: RequestInit = {}): Promise<T> {
  const headers = new Headers(options.headers)
  if (options.body && !headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  const method = (options.method ?? 'GET').toUpperCase()
  if (!['GET', 'HEAD', 'OPTIONS'].includes(method)) {
    const csrf = cookieValue('mailsendbox_csrf')
    if (csrf) headers.set('X-CSRF-Token', csrf)
  }
  const response = await fetch(path, { ...options, credentials: 'include', headers })
  if (response.status === 401) unauthorizedHandler?.()
  if (!response.ok) {
    let payload: { error?: APIErrorPayload } = {}
    try { payload = await response.json() as { error?: APIErrorPayload } } catch { /* malformed upstream error */ }
    const error = payload.error
    throw new ApiError(response.status, error?.code ?? 'request_failed', error?.message ?? '请求失败', error?.request_id)
  }
  if (response.status === 204) return undefined as T
  return await response.json() as T
}
