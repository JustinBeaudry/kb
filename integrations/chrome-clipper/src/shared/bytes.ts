export const MAX_MARKDOWN_BYTES = 8 * 1024 * 1024;
export const MAX_NOTE_BYTES = 16 * 1024;
export const MAX_TITLE_BYTES = 1024;
export const MAX_SOURCE_URL_BYTES = 8192;

export const utf8Size = (text: string): number => new TextEncoder().encode(text).byteLength;

export function normalizeText(text: string): string {
  // Chrome 116 predates toWellFormed. The UTF-8 encoder replaces lone surrogates.
  return new TextDecoder("utf-8", { ignoreBOM: true }).decode(new TextEncoder().encode(text.replaceAll("\0", "")));
}

export function encodeBase64(bytes: Uint8Array): string {
  // Keep arguments to String.fromCharCode bounded for large articles.
  const chunks: string[] = [];
  for (let start = 0; start < bytes.length; start += 24_576) {
    chunks.push(btoa(String.fromCharCode(...bytes.subarray(start, start + 24_576))));
  }
  return chunks.join("");
}
