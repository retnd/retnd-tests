export const CORRELATION_ID = /cid_[A-Za-z0-9]+/;

export function findCorrelationId(text: string): string | undefined {
  return text.match(CORRELATION_ID)?.[0];
}
