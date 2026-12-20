import { describe, expect, it } from "vitest";

import { findCorrelationId } from "./correlation";

const URL_SAFE_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

function mintId(firstSextet: number): string {
  const bytes = Buffer.from([firstSextet << 2, 0x11, 0x22, 0x33, 0x44, 0x55]);
  return "cid_" + bytes.toString("base64url");
}

describe("findCorrelationId", () => {
  it("reads an id that starts with a hyphen, the one in the kept screenshot", () => {
    expect(findCorrelationId("correlation id cid_-prUjBuS")).toBe("cid_-prUjBuS");
  });

  it("reads an id that starts with an underscore", () => {
    expect(findCorrelationId("correlation id cid__aB3dEfG")).toBe("cid__aB3dEfG");
  });

  it("returns the whole id when a hyphen or underscore sits in the middle", () => {
    expect(findCorrelationId("id cid_AB-cdE_f ok")).toBe("cid_AB-cdE_f");
  });

  it("reads an id made only of letters and digits", () => {
    expect(findCorrelationId("id cid_AbC123xy")).toBe("cid_AbC123xy");
  });

  it("reads every id the generator can mint, whatever its first character", () => {
    for (let sextet = 0; sextet < 64; sextet += 1) {
      const id = mintId(sextet);
      expect(id[4], `sextet ${sextet} starts the id`).toBe(URL_SAFE_ALPHABET[sextet]);
      expect(findCorrelationId(`Advanced details\ncorrelation id ${id}\nmessage`), id).toBe(id);
    }
  });

  it("reads the placeholder the generator falls back to", () => {
    expect(findCorrelationId("correlation id cid_unavailable")).toBe("cid_unavailable");
  });

  it("finds nothing in text without an id", () => {
    expect(findCorrelationId("correlation id unavailable")).toBeUndefined();
  });
});
