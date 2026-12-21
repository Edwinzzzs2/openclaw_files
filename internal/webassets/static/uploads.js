import {
  APIError,
  cancelUpload as cancelRemoteUpload,
  createUpload,
  getUpload,
  loadTransferStatus,
  probeUploadEndpoint,
  uploadChunk,
} from "./api.js";

const IOS_DEVICE = isIOSDevice();
const MAX_CONCURRENT_UPLOADS = IOS_DEVICE ? 1 : 2;
const LAN_CHUNK_CONCURRENCY = IOS_DEVICE ? 4 : 6;
const STUN_DEFAULT_CONCURRENCY = 3;
const STABLE_CHUNK_CONCURRENCY = 2;
const LAN_DESKTOP_CHUNK_SIZE = 8 * 1024 * 1024;
const LAN_IOS_CHUNK_SIZE = 4 * 1024 * 1024;
const WAN_CHUNK_SIZE = 2 * 1024 * 1024;
const WS_LAN_DESKTOP_CHUNK_SIZE = 4 * 1024 * 1024;
const WS_LAN_IOS_CHUNK_SIZE = 2 * 1024 * 1024;
const WS_WAN_CHUNK_SIZE = 1 * 1024 * 1024;
const WS_STUN_CONCURRENCY = 6;
const WS_CONNECT_TIMEOUT = 4000;
const WS_MAX_PIPELINE_PER_SOCKET = 2;
const TARGET_CHUNK_SIZE = IOS_DEVICE ? LAN_IOS_CHUNK_SIZE : LAN_DESKTOP_CHUNK_SIZE;
const MIN_CHUNK_SIZE = 256 * 1024;
const LAN_PROBE_TIMEOUT = 1500;
const STUN_SHARD_PROBE_TIMEOUT = 2500;
const LAN_PROBE_SUCCESS_CACHE = 30_000;
const LAN_PROBE_FAILURE_CACHE = 10_000;
const STUN_SHARD_CACHE = 60_000;
const TRANSFER_DISCOVERY_TIMEOUT = 4000;
const SPEED_WINDOW_MS = 2000;
const RETRY_DELAYS = [800, 2000, 4500];
let nextLocalID = 1;

export class UploadQueue extends EventTarget {
  constructor() {
    super();
    this.items = [];
    this.requiresForeground = IOS_DEVICE;
    this.activeCount = 0;
    this.lastProgressNotification = -Infinity;
    this.progressNotificationTimer = 0;
    this.lanProbeEndpoint = "";
    this.lanProbeAvailable = false;
    this.lanProbeCheckedAt = 0;
    this.lanProbePromise = null;
    this.stunShardProbeEndpoint = "";
    this.stunShardAvailable = false;
    this.stunShardCheckedAt = 0;
    this.stunShardPromise = null;
  }

  addFiles(files, directory) {
    for (const file of files) {
      const item = {
        localID: `local-${nextLocalID++}`,
        file,
        directory,
        remoteID: "",
        offset: 0,
        inflightBytes: 0,
        inflightMap: new Map(),
        speedSamples: [],
        chunkSize: WAN_CHUNK_SIZE,
        transferToken: "",
        transferEndpoint: "",
        lanEndpoint: "",
        stunEndpoint: "",
        stunShardEndpoints: [],
        stunActiveEndpoints: [],
        route: "stable",
        routeAdvancePromise: null,
        status: "queued",
        speed: 0,
        error: "",
        pauseReason: "",
        result: null,
        abortControllers: new Set(),
        sockets: new Set(),
      };
      this.items.unshift(item);
    }
    this.notify();
    this.pump();
  }

  abortItem(item) {
    for (const controller of item.abortControllers) {
      controller.abort();
    }
    item.abortControllers.clear();
    if (item.sockets) {
      for (const ws of item.sockets) {
        try {
          ws.close();
        } catch {
          // Ignore close errors.
        }
      }
      item.sockets.clear();
    }
    item.inflightMap.clear();
    item.inflightBytes = 0;
  }

  pause(localID) {
    const item = this.find(localID);
    if (!item || !["uploading", "retrying", "queued"].includes(item.status)) return;
    item.status = "paused";
    item.pauseReason = "user";
    item.speed = 0;
    item.speedSamples = [];
    this.abortItem(item);
    this.notify();
  }

  resume(localID) {
    const item = this.find(localID);
    if (!item || !["paused", "error"].includes(item.status)) return;
    item.status = "queued";
    item.pauseReason = "";
    item.error = "";
    item.speedSamples = [];
    this.notify();
    this.pump();
  }

  hasActiveUploads() {
    return this.items.some((item) =>
      ["uploading", "retrying", "queued"].includes(item.status),
    );
  }

  resumeAfterBackground() {
    let resumed = 0;
    for (const item of this.items) {
      if (item.status !== "paused" || item.pauseReason !== "background") continue;
      item.status = "queued";
      item.pauseReason = "";
      item.error = "";
      item.speedSamples = [];
      resumed++;
    }
    if (resumed > 0) {
      this.notify();
      this.pump();
    }
    return resumed;
  }

  async cancel(localID) {
    const item = this.find(localID);
    if (!item) return;
    item.status = "cancelled";
    item.speed = 0;
    item.speedSamples = [];
    this.abortItem(item);
    this.clearStoredSession(item);
    try {
      await cancelRemoteUpload(item.remoteID);
    } catch {
      // Local cancellation should still remove the task if the server session expired.
    }
    this.items = this.items.filter((candidate) => candidate.localID !== localID);
    this.notify();
    this.pump();
  }

  clearCompleted() {
    this.items = this.items.filter((item) => item.status !== "complete");
    this.notify();
  }

  find(localID) {
    return this.items.find((item) => item.localID === localID);
  }

  notify() {
    this.dispatchEvent(new CustomEvent("change", { detail: this.items }));
  }

  pump() {
    while (this.activeCount < MAX_CONCURRENT_UPLOADS) {
      const item = this.items.find((candidate) => candidate.status === "queued");
      if (!item) return;
      this.activeCount++;
      this.run(item)
        .catch((error) => {
          if (error?.name === "AbortError" || item.status === "paused" || item.status === "cancelled") {
            return;
          }
          if (document.visibilityState === "hidden") {
            item.status = "paused";
            item.pauseReason = "background";
            item.error = "";
            item.speed = 0;
            item.speedSamples = [];
            this.abortItem(item);
            this.notify();
            return;
          }
          item.status = "error";
          item.error = error?.message || "上传失败";
          item.speed = 0;
          this.abortItem(item);
          this.notify();
        })
        .finally(() => {
          this.activeCount--;
          this.abortItem(item);
          this.pump();
        });
    }
  }

  async run(item) {
    item.status = "uploading";
    item.speedSamples = [];
    item.inflightMap.clear();
    item.inflightBytes = 0;
    this.notify();

    let status = await this.restoreOrCreate(item);
    item.remoteID = status.id;
    item.offset = status.uploadedBytes ?? status.offset ?? 0;
    item.transferToken = status.transferToken || "";
    await this.selectInitialTransferRoute(item);
    const serverMaxChunk = status.chunkSize || TARGET_CHUNK_SIZE;
    const preferredChunk = item.route === "lan" ? TARGET_CHUNK_SIZE : WAN_CHUNK_SIZE;
    item.chunkSize = Math.max(
      MIN_CHUNK_SIZE,
      Math.min(serverMaxChunk, preferredChunk),
    );
    this.notify();
    if (status.completed) {
      this.finish(item, status.file);
      return;
    }

    if (typeof WebSocket === "function" && item.file.size > 0) {
      const wsOutcome = await this.runWebSocketPipeline(item, status, serverMaxChunk);
      if (wsOutcome.completedFile) {
        this.finish(item, wsOutcome.completedFile);
        return;
      }
      if (item.status === "paused" || item.status === "cancelled") {
        return;
      }
      if (wsOutcome.latestStatus) {
        status = wsOutcome.latestStatus;
        item.offset = status.uploadedBytes ?? status.offset ?? item.offset;
        if (status.completed) {
          this.finish(item, status.file);
          return;
        }
      }
    }

    const pendingChunks = buildMissingChunks(
      item.file.size,
      status.ranges,
      status.offset || 0,
      item.chunkSize,
    );
    if (pendingChunks.length === 0) {
      const latest = await getUpload(item.remoteID);
      if (latest.completed) {
        this.finish(item, latest.file);
      }
      return;
    }

    let nextIndex = 0;
    let completedFile = null;
    let fatalError = null;
    const targetConcurrency = this.concurrencyForItem(item);
    const workerCount = Math.min(targetConcurrency, pendingChunks.length);

    const worker = async (workerIndex) => {
      while (!fatalError && !completedFile) {
        if (item.status !== "uploading" && item.status !== "retrying") return;
        const index = nextIndex++;
        if (index >= pendingChunks.length) return;
        const part = pendingChunks[index];
        const partLength = part.end - part.start;
        const partKey = `${part.start}:${part.end}`;
        const sourceChunk = item.file.slice(part.start, part.end);
        const chunk = IOS_DEVICE
          ? await materializeChunk(sourceChunk)
          : sourceChunk;
        if (fatalError || completedFile || (item.status !== "uploading" && item.status !== "retrying")) {
          return;
        }
        try {
          const response = await this.sendPartWithRetry(item, part.start, chunk, partLength, partKey, workerIndex);
          item.inflightMap.delete(partKey);
          this.recalculateInflight(item);
          const confirmed = response.uploadedBytes ?? response.offset ?? (item.offset + partLength);
          item.offset = Math.max(item.offset, Math.min(item.file.size, confirmed));
          if (response.transferToken) {
            item.transferToken = response.transferToken;
          }
          if (item.status === "retrying") {
            item.status = "uploading";
            item.error = "";
          }
          this.notifyProgress();
          if (response.completed) {
            completedFile = response.file;
            return;
          }
        } catch (error) {
          item.inflightMap.delete(partKey);
          this.recalculateInflight(item);
          if (error?.name === "AbortError" || item.status === "paused" || item.status === "cancelled") {
            return;
          }
          if (!fatalError) {
            fatalError = error;
            this.abortItem(item);
          }
          return;
        }
      }
    };

    await Promise.all(Array.from({ length: workerCount }, (_, idx) => worker(idx)));

    if (completedFile) {
      this.finish(item, completedFile);
      return;
    }
    if (fatalError) {
      throw fatalError;
    }
  }

  recordTransferBytes(item, deltaBytes) {
    if (deltaBytes <= 0) return;
    const now = performance.now();
    item.speedSamples.push({ time: now, bytes: deltaBytes });
    const cutoff = now - SPEED_WINDOW_MS;
    while (item.speedSamples.length > 0 && item.speedSamples[0].time < cutoff) {
      item.speedSamples.shift();
    }
    if (item.speedSamples.length === 0) return;
    let totalBytes = 0;
    for (const sample of item.speedSamples) {
      totalBytes += sample.bytes;
    }
    const spanSeconds = Math.max((now - item.speedSamples[0].time) / 1000, 0.35);
    const measuredSpeed = totalBytes / spanSeconds;
    item.speed = item.speed > 0
      ? (item.speed * 0.65) + (measuredSpeed * 0.35)
      : measuredSpeed;
  }

  recalculateInflight(item) {
    let total = 0;
    for (const loaded of item.inflightMap.values()) {
      total += loaded;
    }
    item.inflightBytes = total;
  }

  async restoreOrCreate(item) {
    const storedID = localStorage.getItem(this.storageKey(item));
    if (storedID) {
      try {
        const status = await getUpload(storedID);
        if (
          status.name === item.file.name &&
          status.size === item.file.size &&
          status.directory === item.directory
        ) {
          item.remoteID = status.id;
          item.transferToken = status.transferToken || "";
          return status;
        }
      } catch (error) {
        if (!(error instanceof APIError) || error.status !== 404) throw error;
      }
      localStorage.removeItem(this.storageKey(item));
    }

    const status = await createUpload({
      directory: item.directory,
      name: item.file.name,
      size: item.file.size,
      lastModified: item.file.lastModified,
    });
    item.remoteID = status.id;
    item.transferToken = status.transferToken || "";
    localStorage.setItem(this.storageKey(item), status.id);
    return status;
  }

  wsUploadURL(item, workerIndex = 0) {
    const endpoint = this.endpointForWorker(item, workerIndex);
    const baseOrigin = endpoint || window.location.origin;
    const wsOrigin = baseOrigin.replace(/^http:\/\//i, "ws://").replace(/^https:\/\//i, "wss://");
    const path = `/api/uploads/${encodeURIComponent(item.remoteID)}/ws`;
    if (endpoint && item.transferToken) {
      return `${wsOrigin}${path}?transfer_token=${encodeURIComponent(item.transferToken)}`;
    }
    return `${wsOrigin}${path}`;
  }

  openUploadSocket(item, url) {
    return new Promise((resolve) => {
      let settled = false;
      let ws;
      try {
        ws = new WebSocket(url);
        ws.binaryType = "arraybuffer";
      } catch {
        resolve(null);
        return;
      }
      const timer = setTimeout(() => {
        if (settled) return;
        settled = true;
        try {
          ws.close();
        } catch {
          // Ignore.
        }
        resolve(null);
      }, WS_CONNECT_TIMEOUT);

      ws.addEventListener("open", () => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        if (item.status !== "uploading" && item.status !== "retrying") {
          try {
            ws.close();
          } catch {
            // Ignore.
          }
          resolve(null);
          return;
        }
        item.sockets.add(ws);
        resolve(ws);
      }, { once: true });

      ws.addEventListener("error", () => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolve(null);
      }, { once: true });

      ws.addEventListener("close", () => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolve(null);
      }, { once: true });
    });
  }

  async runWebSocketPipeline(item, status, serverMaxChunk) {
    const preferredWSChunk = item.route === "lan"
      ? (IOS_DEVICE ? WS_LAN_IOS_CHUNK_SIZE : WS_LAN_DESKTOP_CHUNK_SIZE)
      : WS_WAN_CHUNK_SIZE;
    const wsChunkSize = Math.max(
      MIN_CHUNK_SIZE,
      Math.min(serverMaxChunk, preferredWSChunk),
    );
    const queue = buildMissingChunks(
      item.file.size,
      status.ranges,
      status.offset || 0,
      wsChunkSize,
    );
    if (queue.length === 0) {
      return { completedFile: null };
    }

    const desiredSockets = item.route === "lan"
      ? LAN_CHUNK_CONCURRENCY
      : item.route === "stun"
        ? WS_STUN_CONCURRENCY
        : 3;
    const socketCount = Math.min(desiredSockets, queue.length);

    const connected = (await Promise.all(
      Array.from({ length: socketCount }, (_, idx) =>
        this.openUploadSocket(item, this.wsUploadURL(item, idx)),
      ),
    )).filter(Boolean);

    if (connected.length === 0) {
      return { completedFile: null };
    }

    let completedFile = null;
    let activeWorkers = connected.length;
    const wakeWaiters = new Set();
    const wakeAll = () => {
      for (const resolve of wakeWaiters) resolve();
      wakeWaiters.clear();
    };
    const waitForEvent = (ms = 100) => new Promise((resolve) => {
      const timer = setTimeout(() => {
        wakeWaiters.delete(done);
        resolve();
      }, ms);
      const done = () => {
        clearTimeout(timer);
        wakeWaiters.delete(done);
        resolve();
      };
      wakeWaiters.add(done);
    });

    const runSocketWorker = async (ws) => {
      const unacked = new Map(); // offset -> { part, length, partKey, reported }
      let closed = false;

      const syncBufferedProgress = () => {
        if (unacked.size === 0) return;
        let totalQueued = 0;
        for (const entry of unacked.values()) {
          totalQueued += entry.length;
        }
        const buffered = Math.max(0, ws.bufferedAmount || 0);
        let drained = Math.max(0, totalQueued - buffered);
        let anyDelta = false;
        for (const entry of unacked.values()) {
          const entryDrained = Math.min(entry.length, drained);
          drained -= entryDrained;
          if (entryDrained > entry.reported) {
            const delta = entryDrained - entry.reported;
            entry.reported = entryDrained;
            item.inflightMap.set(entry.partKey, entryDrained);
            this.recordTransferBytes(item, delta);
            anyDelta = true;
          }
        }
        if (anyDelta) {
          this.recalculateInflight(item);
          this.notifyProgress();
        }
      };

      const drainTimer = setInterval(syncBufferedProgress, 100);

      ws.addEventListener("message", (event) => {
        let ack;
        try {
          ack = JSON.parse(String(event.data || ""));
        } catch {
          return;
        }
        if (ack.type === "error") {
          closed = true;
          try {
            ws.close();
          } catch {
            // Ignore.
          }
          wakeAll();
          return;
        }
        if (ack.type !== "ack") return;
        const entry = unacked.get(ack.ackOffset);
        if (entry) {
          unacked.delete(ack.ackOffset);
          item.inflightMap.delete(entry.partKey);
          const remainingDelta = entry.length - entry.reported;
          if (remainingDelta > 0) {
            this.recordTransferBytes(item, remainingDelta);
          }
          this.recalculateInflight(item);
        }
        const confirmed = ack.uploadedBytes ?? ack.offset ?? 0;
        if (confirmed > item.offset) {
          item.offset = Math.min(item.file.size, confirmed);
        }
        if (ack.completed && ack.file) {
          completedFile = ack.file;
        }
        this.notifyProgress();
        wakeAll();
      });

      const onDisconnect = () => {
        closed = true;
        wakeAll();
      };
      ws.addEventListener("close", onDisconnect, { once: true });
      ws.addEventListener("error", onDisconnect, { once: true });

      try {
        while (!closed && !completedFile) {
          if (item.status !== "uploading" && item.status !== "retrying") break;

          syncBufferedProgress();

          if (
            queue.length > 0 &&
            unacked.size < WS_MAX_PIPELINE_PER_SOCKET &&
            ws.bufferedAmount <= wsChunkSize
          ) {
            const part = queue.shift();
            const partLength = part.end - part.start;
            const partKey = `${part.start}:${part.end}`;
            let rawBuffer;
            try {
              rawBuffer = await item.file.slice(part.start, part.end).arrayBuffer();
            } catch {
              queue.unshift(part);
              closed = true;
              break;
            }
            if (closed || completedFile || ws.readyState !== WebSocket.OPEN || (item.status !== "uploading" && item.status !== "retrying")) {
              queue.unshift(part);
              break;
            }
            const packet = new Uint8Array(16 + partLength);
            const view = new DataView(packet.buffer);
            view.setBigUint64(0, BigInt(part.start), false);
            view.setBigUint64(8, BigInt(partLength), false);
            packet.set(new Uint8Array(rawBuffer), 16);

            unacked.set(part.start, {
              part,
              length: partLength,
              partKey,
              reported: 0,
            });
            item.inflightMap.set(partKey, 0);
            try {
              ws.send(packet);
            } catch {
              unacked.delete(part.start);
              item.inflightMap.delete(partKey);
              queue.unshift(part);
              closed = true;
              break;
            }
            continue;
          }

          if (queue.length === 0 && unacked.size === 0) {
            // Wait briefly in case a sibling socket disconnects and returns unacked parts to queue.
            if (activeWorkers <= 1) break;
            await waitForEvent(120);
            if (queue.length === 0 && unacked.size === 0 && activeWorkers <= 1) break;
            continue;
          }

          await waitForEvent(80);
        }
      } finally {
        clearInterval(drainTimer);
        item.sockets.delete(ws);
        try {
          if (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING) {
            ws.close();
          }
        } catch {
          // Ignore.
        }
        if (!completedFile && unacked.size > 0) {
          const requeue = [];
          for (const entry of unacked.values()) {
            item.inflightMap.delete(entry.partKey);
            requeue.push(entry.part);
          }
          unacked.clear();
          this.recalculateInflight(item);
          if (item.status === "uploading" || item.status === "retrying") {
            queue.unshift(...requeue);
          }
        }
        activeWorkers--;
        wakeAll();
      }
    };

    await Promise.all(connected.map((ws) => runSocketWorker(ws)));

    if (completedFile) {
      return { completedFile };
    }
    if (item.status === "paused" || item.status === "cancelled") {
      return { completedFile: null };
    }
    try {
      const latestStatus = await getUpload(item.remoteID);
      return {
        completedFile: latestStatus.completed ? latestStatus.file : null,
        latestStatus,
      };
    } catch {
      return { completedFile: null };
    }
  }

  concurrencyForItem(item) {
    if (item.route === "lan") {
      return LAN_CHUNK_CONCURRENCY;
    }
    if (item.route === "stun") {
      if (item.stunActiveEndpoints?.length > 1) {
        return item.stunActiveEndpoints.length;
      }
      return STUN_DEFAULT_CONCURRENCY;
    }
    return STABLE_CHUNK_CONCURRENCY;
  }

  endpointForWorker(item, workerIndex = 0) {
    if (item.route === "stun" && item.stunActiveEndpoints?.length > 0) {
      return item.stunActiveEndpoints[workerIndex % item.stunActiveEndpoints.length];
    }
    return item.transferEndpoint;
  }

  async refreshTransferPlan(item) {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), TRANSFER_DISCOVERY_TIMEOUT);
    try {
      const transfer = await loadTransferStatus({ signal: controller.signal });
      item.lanEndpoint = normalizeEndpoint(transfer.lanBaseUrl);
      item.stunEndpoint = normalizeEndpoint(
        transfer.stunBaseUrl || transfer.baseUrl,
      );
      item.stunShardEndpoints = Array.isArray(transfer.stunShardBaseUrls)
        ? transfer.stunShardBaseUrls.map(normalizeEndpoint).filter(Boolean)
        : [];
      return true;
    } catch {
      return false;
    } finally {
      clearTimeout(timeout);
    }
  }

  async selectInitialTransferRoute(item) {
    await this.refreshTransferPlan(item);
    await this.selectPreferredTransferRoute(item);
  }

  async selectPreferredTransferRoute(item) {
    if (
      item.lanEndpoint &&
      item.transferToken &&
      await this.probeLANEndpoint(item)
    ) {
      item.stunActiveEndpoints = [];
      this.setTransferRoute(item, "lan", item.lanEndpoint);
      return;
    }
    if (item.stunEndpoint && item.transferToken) {
      if (
        item.stunShardEndpoints?.length > 1 &&
        await this.probeSTUNShards(item)
      ) {
        item.stunActiveEndpoints = item.stunShardEndpoints;
      } else {
        item.stunActiveEndpoints = [item.stunEndpoint];
      }
      this.setTransferRoute(item, "stun", item.stunEndpoint);
      return;
    }
    item.stunActiveEndpoints = [];
    this.setTransferRoute(item, "stable", "");
  }

  async probeSTUNShards(item) {
    const firstShard = item.stunShardEndpoints?.[0] || "";
    if (!firstShard) return false;
    if (
      firstShard === this.stunShardProbeEndpoint &&
      this.stunShardCheckedAt > 0 &&
      Date.now() - this.stunShardCheckedAt < STUN_SHARD_CACHE
    ) {
      return this.stunShardAvailable;
    }
    if (firstShard === this.stunShardProbeEndpoint && this.stunShardPromise) {
      return this.stunShardPromise;
    }
    const probe = (async () => {
      const controller = new AbortController();
      const timeout = setTimeout(() => controller.abort(), STUN_SHARD_PROBE_TIMEOUT);
      try {
        await probeUploadEndpoint(
          item.remoteID,
          firstShard,
          item.transferToken,
          controller.signal,
        );
        return true;
      } catch {
        return false;
      } finally {
        clearTimeout(timeout);
      }
    })();
    this.stunShardProbeEndpoint = firstShard;
    this.stunShardPromise = probe;
    try {
      const available = await probe;
      if (this.stunShardProbeEndpoint === firstShard && this.stunShardPromise === probe) {
        this.stunShardAvailable = available;
        this.stunShardCheckedAt = Date.now();
      }
      return available;
    } finally {
      if (this.stunShardPromise === probe) this.stunShardPromise = null;
    }
  }

  async probeLANEndpoint(item) {
    const endpoint = item.lanEndpoint;
    const cacheDuration = this.lanProbeAvailable
      ? LAN_PROBE_SUCCESS_CACHE
      : LAN_PROBE_FAILURE_CACHE;
    if (
      endpoint === this.lanProbeEndpoint &&
      this.lanProbeCheckedAt > 0 &&
      Date.now() - this.lanProbeCheckedAt < cacheDuration
    ) {
      return this.lanProbeAvailable;
    }
    if (endpoint === this.lanProbeEndpoint && this.lanProbePromise) {
      return this.lanProbePromise;
    }

    const probe = this.performLANProbe(item);
    this.lanProbeEndpoint = endpoint;
    this.lanProbePromise = probe;
    try {
      const available = await probe;
      if (this.lanProbeEndpoint === endpoint && this.lanProbePromise === probe) {
        this.lanProbeAvailable = available;
        this.lanProbeCheckedAt = Date.now();
      }
      return available;
    } finally {
      if (this.lanProbePromise === probe) this.lanProbePromise = null;
    }
  }

  async performLANProbe(item) {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), LAN_PROBE_TIMEOUT);
    try {
      await probeUploadEndpoint(
        item.remoteID,
        item.lanEndpoint,
        item.transferToken,
        controller.signal,
      );
      return true;
    } catch {
      return false;
    } finally {
      clearTimeout(timeout);
    }
  }

  async advanceTransferRouteOnce(item, failedRoute, failedEndpoint) {
    if (item.routeAdvancePromise) {
      await item.routeAdvancePromise;
      return;
    }
    if (item.route !== failedRoute || item.transferEndpoint !== failedEndpoint) {
      return;
    }
    const promise = this.advanceTransferRoute(item).finally(() => {
      if (item.routeAdvancePromise === promise) {
        item.routeAdvancePromise = null;
      }
    });
    item.routeAdvancePromise = promise;
    await promise;
  }

  async advanceTransferRoute(item) {
    const failedRoute = item.route;
    const failedEndpoint = item.transferEndpoint;
    await this.refreshTransferPlan(item);

    if (failedRoute === "lan") {
      this.lanProbeAvailable = false;
      this.lanProbeCheckedAt = Date.now();
      if (item.stunEndpoint && item.transferToken) {
        if (item.stunShardEndpoints?.length > 1 && await this.probeSTUNShards(item)) {
          item.stunActiveEndpoints = item.stunShardEndpoints;
        } else {
          item.stunActiveEndpoints = [item.stunEndpoint];
        }
        this.setTransferRoute(item, "stun", item.stunEndpoint);
      } else {
        item.stunActiveEndpoints = [];
        this.setTransferRoute(item, "stable", "");
      }
      return;
    }
    if (failedRoute === "stun" && item.stunActiveEndpoints?.length > 1 && item.stunEndpoint) {
      // Fall back from multi-subdomain shards to primary STUN domain first.
      this.stunShardAvailable = false;
      this.stunShardCheckedAt = Date.now();
      item.stunActiveEndpoints = [item.stunEndpoint];
      return;
    }
    if (
      failedRoute === "stun" &&
      item.stunEndpoint &&
      item.transferToken &&
      item.stunEndpoint !== failedEndpoint
    ) {
      item.stunActiveEndpoints = [item.stunEndpoint];
      this.setTransferRoute(item, "stun", item.stunEndpoint);
      return;
    }
    if (failedRoute === "stable") {
      await this.selectPreferredTransferRoute(item);
      return;
    }
    item.stunActiveEndpoints = [];
    this.setTransferRoute(item, "stable", "");
  }

  setTransferRoute(item, route, endpoint) {
    const previousRoute = item.route;
    item.transferEndpoint = endpoint;
    item.route = route;
    if (route !== previousRoute) {
      this.dispatchEvent(new CustomEvent("routechange", {
        detail: { route },
      }));
    }
  }

  transferRetryMessage(failedRoute, nextRoute) {
    if (failedRoute === "lan" && nextRoute === "stun") {
      return "局域网不可用，正在切换高速通道";
    }
    if (failedRoute === "lan") {
      return "局域网不可用，正在通过稳定通道重试";
    }
    if (failedRoute === "stun" && nextRoute === "stun") {
      return "高速通道已更新，正在重试";
    }
    if (failedRoute === "stun") {
      return "高速通道不可用，正在通过稳定通道重试";
    }
    return "网络异常，正在重试";
  }

  shouldAdvanceTransferRoute(item, error) {
    if (!(error instanceof APIError)) return false;
    if (error.status === 0) return true;
    return item.route !== "stable" &&
      [401, 403, 404, 413, 421, 502, 503, 504].includes(error.status);
  }

  async sendPartWithRetry(item, offset, chunk, chunkLength, partKey, workerIndex = 0) {
    let lastError;
    for (let attempt = 0; attempt <= RETRY_DELAYS.length; attempt++) {
      if (item.status === "paused" || item.status === "cancelled") {
        throw new DOMException("Upload stopped", "AbortError");
      }
      const controller = new AbortController();
      item.abortControllers.add(controller);
      const attemptRoute = item.route;
      const attemptPrimaryEndpoint = item.transferEndpoint;
      const attemptEndpoint = this.endpointForWorker(item, workerIndex);
      let lastLoaded = 0;
      try {
        const result = await uploadChunk(
          item.remoteID,
          offset,
          chunk,
          controller.signal,
          (loaded) => {
            const clamped = Math.min(loaded, chunkLength);
            const delta = clamped - lastLoaded;
            if (delta > 0) {
              lastLoaded = clamped;
              item.inflightMap.set(partKey, clamped);
              this.recalculateInflight(item);
              this.recordTransferBytes(item, delta);
              this.notifyProgress();
            }
          },
          {
            baseURL: attemptEndpoint,
            transferToken: attemptEndpoint ? item.transferToken : "",
          },
        );
        if (chunkLength > lastLoaded) {
          this.recordTransferBytes(item, chunkLength - lastLoaded);
        }
        return result;
      } catch (error) {
        item.inflightMap.delete(partKey);
        this.recalculateInflight(item);
        if (error?.name === "AbortError" || item.status === "paused" || item.status === "cancelled") {
          throw new DOMException("Upload stopped", "AbortError");
        }
        lastError = error;
        if (this.shouldAdvanceTransferRoute(item, error)) {
          await this.advanceTransferRouteOnce(item, attemptRoute, attemptPrimaryEndpoint);
          item.error = this.transferRetryMessage(attemptRoute, item.route);
        }
        if (attempt >= RETRY_DELAYS.length) break;
        item.status = "retrying";
        if (!item.error) item.error = "网络异常，正在重试";
        this.notify();
        await wait(RETRY_DELAYS[attempt]);
      } finally {
        item.abortControllers.delete(controller);
      }
    }
    throw lastError;
  }

  finish(item, file) {
    item.offset = item.file.size;
    item.inflightBytes = 0;
    item.inflightMap.clear();
    item.speedSamples = [];
    item.status = "complete";
    item.pauseReason = "";
    item.result = file;
    item.speed = 0;
    item.error = "";
    this.clearStoredSession(item);
    this.notify();
    this.dispatchEvent(new CustomEvent("complete", { detail: item }));
  }

  storageKey(item) {
    return [
      "clawfiles-upload",
      item.directory,
      item.file.name,
      item.file.size,
      item.file.lastModified,
    ].join(":");
  }

  clearStoredSession(item) {
    localStorage.removeItem(this.storageKey(item));
  }

  notifyProgress() {
    const now = performance.now();
    const elapsed = now - this.lastProgressNotification;
    if (elapsed >= 250) {
      clearTimeout(this.progressNotificationTimer);
      this.progressNotificationTimer = 0;
      this.lastProgressNotification = now;
      this.notify();
      return;
    }
    if (this.progressNotificationTimer) return;
    this.progressNotificationTimer = setTimeout(() => {
      this.progressNotificationTimer = 0;
      this.lastProgressNotification = performance.now();
      this.notify();
    }, 250 - elapsed);
  }
}

function buildMissingChunks(fileSize, ranges, legacyOffset, chunkSize) {
  const normalized = Array.isArray(ranges) && ranges.length > 0
    ? ranges
        .filter((r) => typeof r?.start === "number" && typeof r?.end === "number" && r.end > r.start)
        .map((r) => ({
          start: Math.max(0, r.start),
          end: Math.min(fileSize, r.end),
        }))
        .sort((a, b) => a.start - b.start)
    : legacyOffset > 0
      ? [{ start: 0, end: Math.min(fileSize, legacyOffset) }]
      : [];

  const chunks = [];
  let cursor = 0;
  for (const range of normalized) {
    if (range.start > cursor) {
      pushSlices(chunks, cursor, range.start, chunkSize);
    }
    if (range.end > cursor) {
      cursor = range.end;
    }
  }
  if (cursor < fileSize) {
    pushSlices(chunks, cursor, fileSize, chunkSize);
  }
  return chunks;
}

function pushSlices(target, start, end, chunkSize) {
  for (let offset = start; offset < end; offset += chunkSize) {
    target.push({
      start: offset,
      end: Math.min(offset + chunkSize, end),
    });
  }
}

function wait(milliseconds) {
  return new Promise((resolve) => setTimeout(resolve, milliseconds));
}

function normalizeEndpoint(value) {
  return String(value || "").replace(/\/+$/, "");
}

function isIOSDevice() {
  const userAgent = navigator.userAgent || "";
  return /iPad|iPhone|iPod/.test(userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
}

async function materializeChunk(blob) {
  if (typeof blob.arrayBuffer === "function") {
    return blob.arrayBuffer();
  }
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.addEventListener("load", () => resolve(reader.result));
    reader.addEventListener("error", () => reject(reader.error || new Error("无法读取文件分片")));
    reader.readAsArrayBuffer(blob);
  });
}
