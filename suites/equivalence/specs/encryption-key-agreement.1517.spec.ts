import { backupsOnMedium, expect, keyRows, mustRetnd, retnd, test, type Side } from "../harness/encryption";
import { signIn } from "../harness/fixtures";
import type { Build } from "../harness/tools";
import type { Page } from "@playwright/test";

const clipped = (s: string) => (s.length <= 80 ? s : s.slice(0, 80) + "…");
const squash = (s: string) => s.replace(/\s+/g, " ").trim();

function normalised(text: string, side: Side): string {
  return squash(text.split(side.work).join("<work>").split(side.s3.endpoint).join("<s3>"));
}

async function verifiedOnce(build: Build, side: Side, artifact: string) {
  const deadline = Date.now() + 30_000;
  for (;;) {
    const r = await retnd(build, side, ["encryption", "verify", artifact, "--medium", "store_b", "--allow-egress"]);
    if (!r.stderr.includes("engine-attached") || Date.now() > deadline) return r;
    await new Promise((done) => setTimeout(done, 500));
  }
}

async function openReencrypt(page: Page, uiUrl: string, keyId: string) {
  await page.goto(uiUrl + "/settings");
  const card = page.locator("[data-encryption-card]");
  await expect(card).toBeVisible();
  await card.locator('tr[data-key-id="' + keyId + '"]').getByRole("button", { name: "Re-encrypt…" }).click();
  const dialog = page.getByRole("dialog", { name: /^Re-encrypt the copies under / });
  await expect(dialog).toBeVisible();
  return dialog;
}

async function dryRun(build: Build, side: Side, keyId: string, to?: string) {
  return retnd(build, side, ["encryption", "reencrypt", "--key", keyId, ...(to ? ["--to", to] : []), "--dry-run"]);
}

test.describe("retnd#1517: the browser and the CLI agree on a refused move and on the same move once the tier has moved", () => {
  test("one refusal and one success, equal in the state they leave", async ({ page, twins }) => {
    const { build, ui, cli, stack } = twins;
    const first = ui.firstKey;
    expect(cli.firstKey).toBe(first);
    expect(cli.secondKey).toBe(ui.secondKey);

    const start = await keyRows(build, ui);
    expect(await keyRows(build, cli)).toEqual(start);
    expect(start).toEqual(
      [
        { id: first, status: "superseded", suite: expect.any(String), provider: "external", copies: 2 },
        { id: ui.secondKey, status: "active", suite: expect.any(String), provider: "external", copies: 1 }
      ].sort((a, b) => a.id.localeCompare(b.id))
    );
    expect(backupsOnMedium(ui, "bucket-a").count).toBe(3);
    expect(backupsOnMedium(cli, "bucket-a").count).toBe(3);
    expect(backupsOnMedium(ui, "bucket-b").count).toBe(0);
    expect(backupsOnMedium(cli, "bucket-b").count).toBe(0);

    await signIn(page, stack);

    const refusing = await openReencrypt(page, stack.uiUrl, first);
    const copies = refusing.getByRole("table", { name: "Copies under this key" });
    const rows = copies.locator("tbody tr");
    await expect(rows).toHaveCount(2);
    await expect(refusing).toContainText("No copy under");
    await expect(refusing.getByRole("button", { name: "Choose a destination" })).toBeDisabled();
    await expect(refusing.getByRole("radio")).toHaveCount(0);
    const onCard = new Map<string, string>();
    for (let i = 0; i < 2; i++) {
      const row = rows.nth(i);
      const artifact = squash(await row.locator("td").nth(0).innerText());
      const verdict = row.locator("td").nth(2);
      await expect(verdict).toContainText("refused: ");
      onCard.set(artifact, squash(await verdict.innerText()).replace(/^refused: /, ""));
    }

    const dry = await dryRun(build, cli, first);
    const run = await retnd(build, cli, ["encryption", "reencrypt", "--key", first, "--to", "store_b"]);
    const refusedLine = /^\s*(\S+) on (\S+): refused \((\w+)\): (.*)$/gm;
    const onCli = new Map<string, string>();
    for (const m of dry.stdout.matchAll(refusedLine)) {
      expect(m[2]).toBe("store_a");
      expect(m[3]).toBe("tier_still_selects");
      onCli.set(m[1], clipped(squash(m[4])));
    }
    expect([...onCard.keys()].sort()).toEqual(["production/pg/a.dump", "production/pg/b.dump"]);
    expect(onCard, "the keys card and the CLI dry run name different reasons").toEqual(onCli);
    for (const m of dry.stdout.matchAll(refusedLine)) {
      expect(m[4]).toContain("a retention tier still selects the copy");
      expect(m[4]).toContain("retnd settings patch --tier-medium NAME=store_b");
    }
    expect(dry.code).toBe(0);
    expect(dry.stdout).toContain("dry run: 0 would be re-encrypted, 2 refused; nothing was changed");
    expect(run.code).not.toBe(0);
    expect(run.stdout).toContain("reencrypt: 0 planned, 0 resumed, 0 completed, 0 abandoned, 2 refused");
    await page.keyboard.press("Escape");

    expect(await keyRows(build, ui)).toEqual(start);
    expect(await keyRows(build, cli)).toEqual(start);
    expect(backupsOnMedium(ui, "bucket-b").count).toBe(0);
    expect(backupsOnMedium(cli, "bucket-b").count).toBe(0);
    expect(backupsOnMedium(ui, "bucket-a")).toEqual(backupsOnMedium(cli, "bucket-a"));

    await page.goto(stack.uiUrl + "/settings");
    const picker = page.getByRole("group", { name: "Tier 1" }).getByLabel("Storage medium for tier 1");
    await picker.selectOption("store_b");
    const disclosure = page.getByRole("group", { name: "Storage medium disclosure" });
    if (await disclosure.isVisible()) await disclosure.getByRole("checkbox").check();
    await page.getByRole("button", { name: "Save retention policy" }).click();
    await expect(page.getByText(/Retention policy saved/)).toBeVisible();
    const moved = await retnd(build, cli, ["settings", "patch", "--tier-medium", "daily=store_b", "--acknowledge-medium-disclosure"]);
    expect(moved.code, moved.stderr).toBe(0);

    const moving = await openReencrypt(page, stack.uiUrl, first);
    await moving.getByRole("radio", { name: "store_b" }).click();
    await expect(moving).toContainText("Dry run onto store_b: 2 copies under");
    await expect(moving).toContainText("2 would move, 0 refused.");
    const twinDry = await dryRun(build, cli, first, "store_b");
    expect(twinDry.code, twinDry.stderr).toBe(0);
    expect(twinDry.stdout).toContain("2 would be re-encrypted, 0 refused");

    await moving.getByRole("button", { name: "Re-encrypt 2 copies" }).click();
    await expect(moving.getByRole("status")).toContainText("Started: operation");
    const twinRun = await mustRetnd(build, cli, ["encryption", "reencrypt", "--key", first, "--to", "store_b"]);
    expect(twinRun.stdout).toContain("2 completed, 0 abandoned, 0 refused");

    await expect
      .poll(async () => (await keyRows(build, ui)).find((k) => k.id === first)?.copies, { timeout: 120_000, intervals: [1000] })
      .toBe(0);

    const end = await keyRows(build, ui);
    expect(await keyRows(build, cli)).toEqual(end);
    expect(end.find((k) => k.id === first)).toMatchObject({ status: "superseded", copies: 0 });
    expect(end.find((k) => k.id === ui.secondKey)).toMatchObject({ status: "active", copies: 3 });
    expect(backupsOnMedium(ui, "bucket-b").count).toBe(2);
    expect(backupsOnMedium(ui, "bucket-b")).toEqual(backupsOnMedium(cli, "bucket-b"));
    expect(backupsOnMedium(ui, "bucket-a")).toEqual(backupsOnMedium(cli, "bucket-a"));
    expect(backupsOnMedium(ui, "bucket-a").count).toBe(1);

    await stack.stop();
    for (const side of [ui, cli]) {
      for (const name of ["a.dump", "b.dump"]) {
        const verify = await verifiedOnce(build, side, "production/pg/" + name);
        expect(verify.stdout).toContain("decrypt-verify: 1 passed, 0 failed, 0 could not be checked, 0 refused");
        expect(verify.code).toBe(0);
      }
    }
  });
});
