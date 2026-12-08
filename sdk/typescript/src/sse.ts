// A small Server-Sent Events parser over a fetch body (WHATWG EventSource rules).

/** One dispatched SSE message. */
export interface SSEMessage {
  /** The `event:` field, or "message" when absent. */
  event: string;
  /** The `data:` lines, joined with "\n". */
  data: string;
  /** The last `id:` seen on the stream (it carries over between messages, as in EventSource). */
  id: string;
}

/**
 * Parses a byte stream of Server-Sent Events. Handles LF, CRLF and CR line
 * endings, multi-line `data:`, comments (`: ping`) and chunks that split lines.
 * `onRetry` receives each `retry:` value (ms) as soon as it is read.
 */
export async function* parseSSE(
  body: ReadableStream<Uint8Array>,
  onRetry?: (ms: number) => void,
): AsyncGenerator<SSEMessage, void, undefined> {
  const reader = body.getReader();
  const decoder = new TextDecoder("utf-8");
  let buf = "";
  let first = true;
  let skipLF = false; // previous chunk ended with CR: a leading LF belongs to it

  let event = "";
  let data: string[] = [];
  let id = "";

  const line = (l: string): SSEMessage | undefined => {
    if (l === "") {
      const msg: SSEMessage | undefined =
        data.length > 0 ? { event: event || "message", data: data.join("\n"), id } : undefined;
      event = "";
      data = [];
      return msg;
    }
    if (l.startsWith(":")) return undefined; // comment / keepalive
    const colon = l.indexOf(":");
    let field = l;
    let value = "";
    if (colon >= 0) {
      field = l.slice(0, colon);
      value = l.slice(colon + 1);
      if (value.startsWith(" ")) value = value.slice(1);
    }
    switch (field) {
      case "event":
        event = value;
        break;
      case "data":
        data.push(value);
        break;
      case "id":
        if (!value.includes("\0")) id = value;
        break;
      case "retry":
        if (/^\d+$/.test(value)) onRetry?.(Number(value));
        break;
    }
    return undefined;
  };

  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      let chunk = decoder.decode(value, { stream: true });
      if (first && chunk.length > 0) {
        if (chunk.charCodeAt(0) === 0xfeff) chunk = chunk.slice(1);
        first = false;
      }
      if (skipLF && chunk.startsWith("\n")) chunk = chunk.slice(1);
      skipLF = false;
      buf += chunk;
      let start = 0;
      for (let i = 0; i < buf.length; i++) {
        const c = buf.charCodeAt(i);
        if (c !== 10 && c !== 13) continue;
        const msg = line(buf.slice(start, i));
        if (c === 13) {
          if (i + 1 < buf.length) {
            if (buf.charCodeAt(i + 1) === 10) i++;
          } else {
            skipLF = true;
          }
        }
        start = i + 1;
        if (msg) yield msg;
      }
      buf = buf.slice(start);
    }
    // An incomplete message at end of stream is discarded, as EventSource does.
  } finally {
    // Runs on normal end, on error, and when the consumer stops early.
    reader.cancel().catch(() => {});
  }
}
