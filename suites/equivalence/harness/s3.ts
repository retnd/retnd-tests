import { createHash, randomUUID } from "node:crypto";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";

export interface StoredObject {
  body: Buffer;
  headers: Record<string, string>;
  modified: Date;
}

const xmlEscape = (s: string) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

function readBody(req: IncomingMessage): Promise<Buffer> {
  return new Promise((resolve, reject) => {
    const parts: Buffer[] = [];
    req.on("data", (c: Buffer) => parts.push(c));
    req.on("end", () => resolve(Buffer.concat(parts)));
    req.on("error", reject);
  });
}

function decodeChunked(raw: Buffer): Buffer {
  const out: Buffer[] = [];
  let at = 0;
  for (;;) {
    const eol = raw.indexOf("\r\n", at);
    if (eol < 0) throw new Error("a chunked upload ended inside a chunk header");
    const size = parseInt(raw.subarray(at, eol).toString("latin1").split(";")[0], 16);
    if (Number.isNaN(size)) throw new Error("a chunked upload carried a chunk size that is not hex");
    at = eol + 2;
    if (size === 0) return Buffer.concat(out);
    out.push(raw.subarray(at, at + size));
    at += size + 2;
  }
}

const isChunked = (req: IncomingMessage) =>
  String(req.headers["x-amz-content-sha256"] ?? "").startsWith("STREAMING-") ||
  String(req.headers["content-encoding"] ?? "").includes("aws-chunked");

const etag = (body: Buffer) => '"' + createHash("md5").update(body).digest("hex") + '"';

export class FakeS3 {
  readonly buckets = new Map<string, Map<string, StoredObject>>();
  readonly uploads = new Map<string, { bucket: string; key: string; headers: Record<string, string>; parts: Map<number, Buffer> }>();
  private server: Server | undefined;
  endpoint = "";

  constructor(bucketNames: string[]) {
    for (const name of bucketNames) this.buckets.set(name, new Map());
  }

  async start(): Promise<void> {
    this.server = createServer((req, res) => {
      this.handle(req, res).catch((err: unknown) => {
        if (!res.headersSent) res.writeHead(500, { "content-type": "application/xml" });
        res.end('<Error><Code>InternalError</Code><Message>' + xmlEscape(String(err)) + "</Message></Error>");
      });
    });
    await new Promise<void>((resolve, reject) => {
      this.server!.once("error", reject);
      this.server!.listen({ host: "127.0.0.1", port: 0 }, () => resolve());
    });
    const addr = this.server.address();
    if (addr === null || typeof addr === "string") throw new Error("the fake S3 server has no port");
    this.endpoint = "http://127.0.0.1:" + addr.port;
  }

  async stop(): Promise<void> {
    const server = this.server;
    if (!server) return;
    server.closeAllConnections();
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }

  keys(bucket: string): string[] {
    return [...(this.buckets.get(bucket)?.keys() ?? [])].sort();
  }

  sizes(bucket: string): number[] {
    return [...(this.buckets.get(bucket)?.values() ?? [])].map((o) => o.body.length).sort((a, b) => a - b);
  }

  private fail(res: ServerResponse, status: number, code: string, message: string) {
    res.writeHead(status, { "content-type": "application/xml" });
    res.end('<?xml version="1.0" encoding="UTF-8"?><Error><Code>' + code + "</Code><Message>" + xmlEscape(message) + "</Message></Error>");
  }

  private metaHeaders(req: IncomingMessage): Record<string, string> {
    const kept: Record<string, string> = {};
    for (const [name, value] of Object.entries(req.headers)) {
      if (name.startsWith("x-amz-meta-") && typeof value === "string") kept[name] = value;
      if ((name === "content-type" || name === "cache-control" || name === "content-disposition") && typeof value === "string") kept[name] = value;
    }
    return kept;
  }

  private sendObject(req: IncomingMessage, res: ServerResponse, obj: StoredObject) {
    const headers: Record<string, string | number> = {
      ...obj.headers,
      etag: etag(obj.body),
      "last-modified": obj.modified.toUTCString(),
      "accept-ranges": "bytes"
    };
    let body = obj.body;
    let status = 200;
    const range = /^bytes=(\d*)-(\d*)$/.exec(String(req.headers.range ?? ""));
    if (range) {
      const total = obj.body.length;
      let start = range[1] === "" ? Math.max(0, total - Number(range[2])) : Number(range[1]);
      let end = range[1] === "" || range[2] === "" ? total - 1 : Math.min(Number(range[2]), total - 1);
      if (start >= total) {
        res.writeHead(416, { "content-type": "application/xml" });
        res.end("<Error><Code>InvalidRange</Code></Error>");
        return;
      }
      start = Math.max(0, start);
      end = Math.max(start, end);
      body = obj.body.subarray(start, end + 1);
      status = 206;
      headers["content-range"] = "bytes " + start + "-" + end + "/" + total;
    }
    headers["content-length"] = body.length;
    res.writeHead(status, headers);
    res.end(req.method === "HEAD" ? undefined : body);
  }

  private list(res: ServerResponse, bucket: string, params: URLSearchParams) {
    const store = this.buckets.get(bucket)!;
    const v2 = params.get("list-type") === "2";
    const prefix = params.get("prefix") ?? "";
    const delimiter = params.get("delimiter") ?? "";
    const max = Number(params.get("max-keys") ?? "1000");
    const after = (v2 ? params.get("continuation-token") ?? params.get("start-after") : params.get("marker")) ?? "";
    const url = params.get("encoding-type") === "url";
    const enc = (s: string) => (url ? encodeURIComponent(s).replace(/%2F/g, "/") : xmlEscape(s));
    const contents: string[] = [];
    const prefixes = new Set<string>();
    let last = "";
    let truncated = false;
    let count = 0;
    for (const key of [...store.keys()].sort()) {
      if (!key.startsWith(prefix) || key <= after) continue;
      let entry = key;
      let common: string | undefined;
      if (delimiter !== "") {
        const cut = key.indexOf(delimiter, prefix.length);
        if (cut >= 0) {
          common = key.slice(0, cut + delimiter.length);
          entry = common;
        }
      }
      if (common !== undefined && prefixes.has(common)) continue;
      if (count >= max) {
        truncated = true;
        break;
      }
      count++;
      last = entry;
      if (common !== undefined) {
        prefixes.add(common);
      } else {
        const o = store.get(key)!;
        contents.push(
          "<Contents><Key>" + enc(key) + "</Key><LastModified>" + o.modified.toISOString() + "</LastModified><ETag>" + xmlEscape(etag(o.body)) +
            "</ETag><Size>" + o.body.length + "</Size><StorageClass>STANDARD</StorageClass></Contents>"
        );
      }
    }
    let xml = '<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>' + xmlEscape(bucket) +
      "</Name><Prefix>" + enc(prefix) + "</Prefix>";
    if (delimiter !== "") xml += "<Delimiter>" + xmlEscape(delimiter) + "</Delimiter>";
    if (url) xml += "<EncodingType>url</EncodingType>";
    xml += "<MaxKeys>" + max + "</MaxKeys><IsTruncated>" + truncated + "</IsTruncated>";
    xml += v2 ? "<KeyCount>" + count + "</KeyCount>" : "";
    if (truncated) xml += v2 ? "<NextContinuationToken>" + enc(last) + "</NextContinuationToken>" : "<NextMarker>" + enc(last) + "</NextMarker>";
    xml += contents.join("");
    for (const p of prefixes) xml += "<CommonPrefixes><Prefix>" + enc(p) + "</Prefix></CommonPrefixes>";
    xml += "</ListBucketResult>";
    res.writeHead(200, { "content-type": "application/xml" });
    res.end(xml);
  }

  private async handle(req: IncomingMessage, res: ServerResponse) {
    const url = new URL(req.url ?? "/", "http://fake");    const segments = url.pathname.split("/").filter((s) => s !== "");
    const bucket = decodeURIComponent(segments[0] ?? "");
    const key = decodeURIComponent(segments.slice(1).join("/"));
    const store = this.buckets.get(bucket);
    const method = req.method ?? "GET";
    const q = url.searchParams;

    if (bucket === "") {
      res.writeHead(200, { "content-type": "application/xml" });
      res.end('<?xml version="1.0" encoding="UTF-8"?><ListAllMyBucketsResult><Buckets></Buckets></ListAllMyBucketsResult>');
      return;
    }
    if (!store) {
      await readBody(req);
      this.fail(res, 404, "NoSuchBucket", "the bucket " + bucket + " does not exist");
      return;
    }

    if (key === "") {
      if (method === "HEAD") {
        res.writeHead(200);
        res.end();
      } else if (method === "GET" && q.has("location")) {
        res.writeHead(200, { "content-type": "application/xml" });
        res.end('<?xml version="1.0" encoding="UTF-8"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">us-east-1</LocationConstraint>');
      } else if (method === "GET") {
        this.list(res, bucket, q);
      } else if (method === "POST" && q.has("delete")) {
        const body = (await readBody(req)).toString("utf8");
        const quiet = body.includes("<Quiet>true</Quiet>");
        let out = '<?xml version="1.0" encoding="UTF-8"?><DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">';
        for (const m of body.matchAll(/<Key>([^<]*)<\/Key>/g)) {
          const k = m[1].replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&quot;/g, '"').replace(/&amp;/g, "&");
          store.delete(k);
          if (!quiet) out += "<Deleted><Key>" + xmlEscape(k) + "</Key></Deleted>";
        }
        res.writeHead(200, { "content-type": "application/xml" });
        res.end(out + "</DeleteResult>");
      } else if (method === "PUT") {
        await readBody(req);
        res.writeHead(200);
        res.end();
      } else {
        await readBody(req);
        this.fail(res, 405, "MethodNotAllowed", method + " on a bucket");
      }
      return;
    }

    if (method === "GET" || method === "HEAD") {
      const obj = store.get(key);
      if (!obj) {
        if (method === "HEAD") {
          res.writeHead(404);
          res.end();
        } else {
          this.fail(res, 404, "NoSuchKey", "the key " + key + " does not exist");
        }
        return;
      }
      this.sendObject(req, res, obj);
      return;
    }

    if (method === "DELETE") {
      const uploadId = q.get("uploadId");
      if (uploadId) this.uploads.delete(uploadId);
      else store.delete(key);
      res.writeHead(204);
      res.end();
      return;
    }

    if (method === "POST" && q.has("uploads")) {
      await readBody(req);
      const id = randomUUID();
      this.uploads.set(id, { bucket, key, headers: this.metaHeaders(req), parts: new Map() });
      res.writeHead(200, { "content-type": "application/xml" });
      res.end('<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult><Bucket>' + xmlEscape(bucket) + "</Bucket><Key>" + xmlEscape(key) +
        "</Key><UploadId>" + id + "</UploadId></InitiateMultipartUploadResult>");
      return;
    }

    if (method === "POST" && q.has("uploadId")) {
      await readBody(req);
      const up = this.uploads.get(q.get("uploadId")!);
      if (!up) {
        this.fail(res, 404, "NoSuchUpload", "no such upload");
        return;
      }
      const body = Buffer.concat([...up.parts.entries()].sort((a, b) => a[0] - b[0]).map((e) => e[1]));
      store.set(key, { body, headers: up.headers, modified: new Date() });
      this.uploads.delete(q.get("uploadId")!);
      res.writeHead(200, { "content-type": "application/xml" });
      res.end('<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult><Bucket>' + xmlEscape(bucket) + "</Bucket><Key>" + xmlEscape(key) +
        "</Key><ETag>" + xmlEscape(etag(body)) + "</ETag></CompleteMultipartUploadResult>");
      return;
    }

    if (method === "PUT") {
      const raw = await readBody(req);
      const body = isChunked(req) ? decodeChunked(raw) : raw;
      const partNumber = q.get("partNumber");
      if (q.get("uploadId") && partNumber) {
        const up = this.uploads.get(q.get("uploadId")!);
        if (!up) {
          this.fail(res, 404, "NoSuchUpload", "no such upload");
          return;
        }
        up.parts.set(Number(partNumber), body);
        res.writeHead(200, { etag: etag(body) });
        res.end();
        return;
      }
      const source = req.headers["x-amz-copy-source"];
      if (typeof source === "string") {
        const path = decodeURIComponent(source.replace(/^\//, ""));
        const slash = path.indexOf("/");
        const from = this.buckets.get(path.slice(0, slash))?.get(path.slice(slash + 1));
        if (!from) {
          this.fail(res, 404, "NoSuchKey", "the copy source does not exist");
          return;
        }
        const replace = String(req.headers["x-amz-metadata-directive"] ?? "COPY").toUpperCase() === "REPLACE";
        store.set(key, { body: from.body, headers: replace ? this.metaHeaders(req) : from.headers, modified: new Date() });
        res.writeHead(200, { "content-type": "application/xml" });
        res.end('<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><LastModified>' + new Date().toISOString() + "</LastModified><ETag>" +
          xmlEscape(etag(from.body)) + "</ETag></CopyObjectResult>");
        return;
      }
      store.set(key, { body, headers: this.metaHeaders(req), modified: new Date() });
      res.writeHead(200, { etag: etag(body) });
      res.end();
      return;
    }

    await readBody(req);
    this.fail(res, 405, "MethodNotAllowed", method + " " + url.pathname);
  }
}
