export const transportTypes = [
  "response_header_timeout",
  "connection_failed",
  "connection_interrupted",
  "first_byte_timeout",
] as const;

export type TransportType = (typeof transportTypes)[number];

export function isTransportType(value?: string): value is TransportType {
  return transportTypes.some((type) => type === value);
}
