import { randomBytes } from "node:crypto";

const CHARSET = "qpzry9x8gf2tvdw0s3jn54khce6mua7l";
const GENERATORS = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3];

function polymod(values: number[]): number {
  let chk = 1;
  for (const v of values) {
    const top = chk >>> 25;
    chk = (((chk & 0x1ffffff) << 5) ^ v) >>> 0;
    for (let i = 0; i < 5; i++) {
      if ((top >>> i) & 1) chk = (chk ^ GENERATORS[i]) >>> 0;
    }
  }
  return chk;
}

function bech32Encode(hrp: string, data: Buffer): string {
  const expanded = [...hrp].map((c) => c.charCodeAt(0) >> 5).concat([0], [...hrp].map((c) => c.charCodeAt(0) & 31));
  const fiveBit: number[] = [];
  let acc = 0;
  let bits = 0;
  for (const b of data) {
    acc = (acc << 8) | b;
    bits += 8;
    while (bits >= 5) {
      bits -= 5;
      fiveBit.push((acc >> bits) & 31);
    }
  }
  if (bits > 0) fiveBit.push((acc << (5 - bits)) & 31);
  const poly = polymod([...expanded, ...fiveBit, 0, 0, 0, 0, 0, 0]) ^ 1;
  let out = hrp + "1";
  for (const v of fiveBit) out += CHARSET[v];
  for (let i = 0; i < 6; i++) out += CHARSET[(poly >>> (5 * (5 - i))) & 31];
  return out;
}

export function newAgeIdentity(): string {
  return bech32Encode("age-secret-key-", randomBytes(32)).toUpperCase();
}
