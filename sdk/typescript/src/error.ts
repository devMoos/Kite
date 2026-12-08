/** A non-2xx answer from the Kite server. */
export class KiteError extends Error {
  /** HTTP status code. */
  readonly status: number;
  /** Seconds to wait before retrying, from `Retry-After` (sent with 429). */
  readonly retryAfter?: number;
  /** Parsed response body, if it was JSON. */
  readonly body?: unknown;

  constructor(status: number, message: string, options: { retryAfter?: number; body?: unknown } = {}) {
    super(message);
    this.name = "KiteError";
    this.status = status;
    if (options.retryAfter !== undefined) this.retryAfter = options.retryAfter;
    if (options.body !== undefined) this.body = options.body;
  }

  /** Builds a KiteError from a failed response. Reads the body. */
  static async fromResponse(res: Response): Promise<KiteError> {
    let text = "";
    try {
      text = await res.text();
    } catch {
      // body unreadable: fall back to the status text
    }
    let body: unknown;
    let message = "";
    if (text) {
      try {
        body = JSON.parse(text);
        if (body && typeof body === "object" && typeof (body as { error?: unknown }).error === "string") {
          message = (body as { error: string }).error;
        }
      } catch {
        message = text.trim().slice(0, 500);
      }
    }
    if (!message) message = res.statusText || `HTTP ${res.status}`;
    const ra = res.headers.get("Retry-After");
    const retryAfter = ra !== null && ra.trim() !== "" && Number.isFinite(Number(ra)) ? Number(ra) : undefined;
    return new KiteError(res.status, message, { retryAfter, body });
  }
}
