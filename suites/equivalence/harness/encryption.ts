import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, utimesSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";

import { test as base } from "@playwright/test";

import { newAgeIdentity } from "./age";
import { FakeS3 } from "./s3";
import { bootStack, buildUiBundle, resolveUiDir, type Stack } from "./stack";
import { resolveBuild, WORK_ROOT, type Build, type CliResult } from "./tools";

export interface KeyRow {
  id: string;
  status: string;
  suite: string;
  provider: string;
  copies: number;
}

export interface Side {
  work: string;
  config: string;
  s3: FakeS3;
  firstKey: string;
  secondKey: string;
  transcript: string[];
}

export interface Twins {
  build: Build;
  ui: Side;
  cli: Side;
  stack: Stack;
  identities: [string, string];
}

function commandEnv(): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (!name.startsWith("AWS_")) env[name] = value;
  }
  return { ...env, TZ: "UTC", LC_ALL: "C" };
}

export function retnd(build: Build, side: Side, argv: string[]): Promise<CliResult> {
  return new Promise((resolveRun, reject) => {
    const child = spawn(build.cli, [...argv, "--config", side.config], { cwd: side.work, env: commandEnv(), stdio: ["ignore", "pipe", "pipe"] });
    let stdout = "";
    let stderr = "";
    child.stdout.on("data", (b: Buffer) => (stdout += b.toString()));
    child.stderr.on("data", (b: Buffer) => (stderr += b.toString()));
    const timer = setTimeout(() => child.kill("SIGKILL"), Number(process.env.RETND_STEP_TIMEOUT ?? 180_000));
    child.on("error", (err) => {
      clearTimeout(timer);
      reject(err);
    });
    child.on("close", (code) => {
      clearTimeout(timer);
      side.transcript.push(stdout, stderr);
      resolveRun({ code: code ?? -1, stdout, stderr });
    });
  });
}

export async function mustRetnd(build: Build, side: Side, argv: string[]): Promise<CliResult> {
  const r = await retnd(build, side, argv);
  if (r.code !== 0) {
    throw new Error("retnd " + argv.join(" ") + " exited " + r.code + "\nstdout:\n" + r.stdout + "\nstderr:\n" + r.stderr);
  }
  return r;
}

export async function keyRows(build: Build, side: Side): Promise<KeyRow[]> {
  const r = await mustRetnd(build, side, ["encryption", "key", "list", "--json"]);
  const keys = (JSON.parse(r.stdout).keys ?? []) as Array<{ id: string; status: string; suite: string; provider: string; copies_recording: number }>;
  return keys
    .map((k) => ({ id: k.id, status: k.status, suite: k.suite, provider: k.provider, copies: k.copies_recording }))
    .sort((a, b) => a.id.localeCompare(b.id));
}

export function backupsOnMedium(side: Side, bucket: string): { count: number; sizes: number[] } {
  return { count: side.s3.keys(bucket).length, sizes: side.s3.sizes(bucket) };
}

function writeBackup(side: Side, name: string, daysAgo: number, anchor: number) {
  const body = Buffer.concat([0, 1, 2, 3, 4, 5, 6, 7].map((i) => createHash("sha256").update(name + ":" + i).digest())).subarray(0, 256);
  const full = Buffer.alloc(8192);
  for (let at = 0; at < full.length; at += body.length) body.copy(full, at);
  const path = resolve(side.work, "remote", "production", "pg", name);
  writeFileSync(path, full);
  const when = new Date(anchor - daysAgo * 24 * 3600 * 1000 - 3600 * 1000);
  utimesSync(path, when, when);
}

function configFor(side: Side): string {
  const w = side.work;
  const e = side.s3.endpoint;
  return [
    "poll_interval: 15m",
    "state:",
    "  database: " + w + "/state.db",
    "storage_mediums:",
    "  - id: store_a",
    "    type: s3",
    "    bucket: bucket-a",
    "    region: us-east-1",
    "    endpoint: " + e,
    "    credentials:",
    "      file: " + w + "/s3.creds",
    "  - id: store_b",
    "    type: s3",
    "    bucket: bucket-b",
    "    region: us-east-1",
    "    endpoint: " + e,
    "    credentials:",
    "      file: " + w + "/s3.creds",
    "sources:",
    "  - id: production",
    "    backup_sets:",
    "      - id: pg",
    "        remote: {type: local}",
    "        remote_path: " + w + "/remote/production/pg",
    "        local_path: " + w + "/local/production/pg",
    '        include: ["*.dump"]',
    "        completion: {strategy: rename}",
    "        stale_after: 30h",
    "        validation: {hash: sha256}",
    "retention:",
    "  timezone: UTC",
    "  week_starts_on: monday",
    "  tiers:",
    "    - {name: daily, granularity: day, keep: 7, medium: store_a}",
    ""
  ].join("\n");
}

async function prepare(build: Build, label: string, anchor: number, identities: [string, string]): Promise<Side> {
  const work = resolve(WORK_ROOT, "equiv-enc-" + label + "-" + process.pid + "-" + Math.floor(Math.random() * 1e6));
  for (const dir of ["remote/production/pg", "local/production/pg", "keys", "state"]) mkdirSync(resolve(work, dir), { recursive: true });
  const s3 = new FakeS3(["bucket-a", "bucket-b"]);
  await s3.start();
  writeFileSync(resolve(work, "s3.creds"), "[default]\naws_access_key_id = fake\naws_secret_access_key = fake\n", { mode: 0o600 });
  const first = resolve(work, "keys", "r1.txt");
  const second = resolve(work, "keys", "r2.txt");
  writeFileSync(first, identities[0] + "\n", { mode: 0o600 });
  writeFileSync(second, identities[1] + "\n", { mode: 0o600 });
  const side: Side = { work, config: resolve(work, "config.yaml"), s3, firstKey: "", secondKey: "", transcript: [] };
  writeFileSync(side.config, configFor(side), { mode: 0o600 });

  await mustRetnd(build, side, ["encryption", "policy", "patch", "--mode", "required", "--external-file", first]);
  writeBackup(side, "a.dump", 2, anchor);
  writeBackup(side, "b.dump", 1, anchor);
  await mustRetnd(build, side, ["run"]);
  const before = await keyRows(build, side);
  if (before.length !== 1) throw new Error("the first run should leave one key, have " + JSON.stringify(before));
  side.firstKey = before[0].id;

  await mustRetnd(build, side, ["encryption", "policy", "patch", "--external-file", second, "--keep-previous"]);
  writeBackup(side, "c.dump", 0, anchor);
  await mustRetnd(build, side, ["run"]);
  const other = (await keyRows(build, side)).find((k) => k.id !== side.firstKey);
  if (!other) throw new Error("a backup made after the provider moved should land under a second key");
  side.secondKey = other.id;
  await mustRetnd(build, side, ["encryption", "key", "supersede", side.firstKey]);
  return side;
}

export const test = base.extend<{ twins: Twins }>({
  twins: async ({}, use) => {
    const build = resolveBuild();
    const anchor = Date.now();
    const identities: [string, string] = [newAgeIdentity(), newAgeIdentity()];
    const ui = await prepare(build, "ui", anchor, identities);
    const cli = await prepare(build, "cli", anchor, identities);
    const stack = await bootStack(build, ui.work, buildUiBundle(resolveUiDir(build)));
    try {
      await use({ build, ui, cli, stack, identities });
    } finally {
      await stack.stop();
      await ui.s3.stop();
      await cli.s3.stop();
    }
  }
});

export { expect } from "@playwright/test";
