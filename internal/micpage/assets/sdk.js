// @sparklecomputer/sdk/browser, bundled by scripts/bundle-sdk.sh. Don't edit it.
// src/core.ts
function retryDelay(error, retry) {
  if (error?.retryAfter !== undefined)
    return error.retryAfter * 1000;
  return Math.min(8000, 500 * 2 ** retry) * (0.75 + Math.random() * 0.25);
}
function sleep(ms, signal) {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(signal.reason);
      return;
    }
    const onAbort = () => {
      clearTimeout(timer);
      reject(signal?.reason);
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

// src/audio.ts
var AUDIO_SAMPLE_RATES = [16000, 24000, 44100, 48000];

class SparkleAudioError extends Error {
  name = "SparkleAudioError";
  code;
  source;
  constructor(code, message, source, cause) {
    super(message, cause === undefined ? undefined : { cause });
    this.code = code;
    this.source = source;
  }
}
function parseAudioMessage(data) {
  if (typeof data !== "string")
    return;
  let message;
  try {
    message = JSON.parse(data);
  } catch {
    return;
  }
  if (!isRecord(message))
    return;
  switch (message.type) {
    case "ready":
    case "closed":
      return { type: message.type };
    case "interim":
      return (message.source === "local" || message.source === "remote") && typeof message.text === "string" ? { type: "interim", source: message.source, text: message.text } : undefined;
    case "turn":
      return isTurn(message.turn) ? { type: "turn", turn: message.turn } : undefined;
    case "error":
      return typeof message.code === "string" ? {
        type: "error",
        code: message.code,
        message: typeof message.message === "string" ? message.message : message.code
      } : undefined;
    default:
      return;
  }
}
function isRecord(value) {
  return typeof value === "object" && value !== null;
}
function isTurn(value) {
  return isRecord(value) && typeof value.id === "string" && typeof value.text === "string" && typeof value.start_s === "number" && typeof value.end_s === "number" && isRecord(value.speaker) && typeof value.speaker.key === "string";
}
function chunkSamples(rate) {
  return Math.round(rate / 10);
}
var WORKLET_PROCESSOR = "sparkle-pcm16";
var WORKLET_SOURCE = String.raw`
function downmix(channels) {
  const first = channels[0];
  if (channels.length === 1) return first;
  const mono = new Float32Array(first.length);
  for (const channel of channels) {
    for (let i = 0; i < mono.length; i++) mono[i] += channel[i];
  }
  for (let i = 0; i < mono.length; i++) mono[i] /= channels.length;
  return mono;
}

class PcmChunker {
  constructor(inputRate, outputRate, chunkSamples) {
    this.step = inputRate / outputRate;
    this.chunkSamples = chunkSamples;
    this.view = new DataView(new ArrayBuffer(chunkSamples * 2));
    this.filled = 0;
    // The next output sample's position in the current block; -1 is the previous block's last.
    this.position = 0;
    this.last = 0;
  }

  // Takes a block of mono samples and returns the chunks it completed.
  push(samples) {
    const done = [];
    const n = samples.length;
    if (n === 0) return done;
    while (this.position <= n - 1) {
      const index = Math.floor(this.position);
      const fraction = this.position - index;
      const a = index < 0 ? this.last : samples[index];
      const b = fraction === 0 ? a : samples[index + 1];
      this.write(a + (b - a) * fraction, done);
      this.position += this.step;
    }
    this.position -= n;
    this.last = samples[n - 1];
    return done;
  }

  write(sample, done) {
    const s = Math.max(-1, Math.min(1, sample));
    this.view.setInt16(this.filled * 2, s < 0 ? s * 0x8000 : s * 0x7fff, true);
    this.filled++;
    if (this.filled === this.chunkSamples) {
      done.push(this.view.buffer);
      this.view = new DataView(new ArrayBuffer(this.chunkSamples * 2));
      this.filled = 0;
    }
  }
}

if (typeof registerProcessor === "function") {
  registerProcessor(
    "${WORKLET_PROCESSOR}",
    class extends AudioWorkletProcessor {
      constructor(options) {
        super();
        const { inputRate, outputRate, chunkSamples } = options.processorOptions;
        this.chunker = new PcmChunker(inputRate, outputRate, chunkSamples);
      }

      process(inputs) {
        const channels = inputs[0];
        if (channels && channels.length > 0) {
          for (const chunk of this.chunker.push(downmix(channels))) {
            this.port.postMessage(chunk, [chunk]);
          }
        }
        return true;
      }
    }
  );
}
`;
var OPEN = 1;
var NORMAL_CLOSURE = 1000;
var SOURCE_STREAMING = "conflict.audio_source_streaming";
var RETRYABLE_CODES = new Set([
  "bad_gateway.transcription",
  "audio.backpressure",
  "audio.session_limit",
  SOURCE_STREAMING
]);

class AudioSocket {
  source;
  #state = "connecting";
  #paused = false;
  #socket;
  #ready = false;
  #wasLive = false;
  #audioSinceTick = false;
  #failures = 0;
  #leaseWaitSince;
  #done = false;
  #onClosed;
  #keepalive;
  #stopping = new AbortController;
  #options;
  constructor(options) {
    this.source = options.source;
    this.#options = options;
  }
  get state() {
    return this.#state;
  }
  start() {
    const keepaliveMs = this.#options.keepaliveMs ?? 5000;
    this.#keepalive = setInterval(() => {
      if (this.#ready && !this.#audioSinceTick)
        this.#sendText({ type: "keepalive" });
      this.#audioSinceTick = false;
    }, keepaliveMs);
    this.#connect();
  }
  send(chunk) {
    if (this.#paused || !this.#ready || this.#socket?.readyState !== OPEN)
      return;
    this.#socket.send(chunk);
    this.#audioSinceTick = true;
  }
  pause() {
    this.#paused = true;
  }
  resume() {
    this.#paused = false;
  }
  sendStop() {
    this.#sendText({ type: "stop" });
  }
  async stop() {
    if (this.#state === "stopped")
      return;
    this.#done = true;
    this.#stopping.abort();
    const socket = this.#socket;
    if (socket?.readyState === OPEN) {
      const closed = new Promise((resolve) => {
        this.#onClosed = resolve;
      });
      this.sendStop();
      let timer;
      await Promise.race([
        closed,
        new Promise((resolve) => {
          timer = setTimeout(resolve, this.#options.stopTimeoutMs ?? 5000);
        })
      ]);
      clearTimeout(timer);
    }
    this.#finish();
  }
  async#connect() {
    for (;; ) {
      if (this.#done)
        return this.#finish();
      this.#setState(this.#wasLive ? "reconnecting" : "connecting");
      let url;
      try {
        ({ url } = await this.#options.session());
      } catch (caught) {
        if (this.#done)
          return this.#finish();
        const error = sessionError(caught, this.source);
        const retry = error.code === SOURCE_STREAMING ? this.#awaitingLease() : this.#wasLive && isRetryable(caught, error.code);
        if (!retry) {
          this.#options.onError(error);
          return this.#finish();
        }
        if (await this.#backoff())
          continue;
        return this.#finish();
      }
      if (this.#done)
        return this.#finish();
      let socket;
      try {
        if (typeof url !== "string")
          throw new TypeError("getSession resolved without a url.");
        socket = this.#options.open(url);
      } catch (caught) {
        this.#options.onError(new SparkleAudioError("audio.connection_failed", caught instanceof Error ? caught.message : "Couldn't open the audio connection.", this.source, caught));
        return this.#finish();
      }
      this.#listen(socket);
      return;
    }
  }
  #listen(socket) {
    this.#socket = socket;
    this.#ready = false;
    let ended;
    socket.addEventListener("message", (event) => {
      if (socket !== this.#socket)
        return;
      const message = parseAudioMessage(event.data);
      switch (message?.type) {
        case "ready":
          this.#ready = true;
          this.#wasLive = true;
          this.#failures = 0;
          this.#leaseWaitSince = undefined;
          this.#setState("live");
          break;
        case "interim":
          this.#options.onInterim(message.text);
          break;
        case "turn":
          this.#options.onTurn(message.turn);
          break;
        case "error":
          ended = { code: message.code, message: message.message };
          break;
        case "closed":
          this.#onClosed?.();
          break;
        case undefined:
          break;
      }
    });
    socket.addEventListener("close", (event) => {
      if (socket !== this.#socket)
        return;
      this.#ready = false;
      this.#onClosed?.();
      const code = ended?.code ?? (event.reason || undefined);
      const error = code === undefined ? undefined : new SparkleAudioError(code, ended?.message ?? code, this.source);
      if (error && !RETRYABLE_CODES.has(error.code)) {
        this.#options.onError(error);
        return this.#finish();
      }
      if (this.#done || !error && event.code === NORMAL_CLOSURE)
        return this.#finish();
      const retry = error?.code === SOURCE_STREAMING ? this.#awaitingLease() : this.#wasLive;
      if (!retry) {
        this.#options.onError(error ?? new SparkleAudioError("audio.connection_failed", "The audio connection closed before the API was ready.", this.source));
        return this.#finish();
      }
      this.#backoff().then((again) => again ? this.#connect() : this.#finish());
    });
  }
  #awaitingLease() {
    const now = Date.now();
    this.#leaseWaitSince ??= now;
    return now - this.#leaseWaitSince < (this.#options.leaseWaitMs ?? 35000);
  }
  async#backoff() {
    this.#setState(this.#wasLive ? "reconnecting" : "connecting");
    const delay = (this.#options.backoffMs ?? ((n) => retryDelay(undefined, n)))(this.#failures);
    this.#failures++;
    try {
      await sleep(delay, this.#stopping.signal);
      return true;
    } catch {
      return false;
    }
  }
  #sendText(message) {
    if (this.#socket?.readyState === OPEN)
      this.#socket.send(JSON.stringify(message));
  }
  #finish() {
    if (this.#state === "stopped")
      return;
    this.#done = true;
    this.#ready = false;
    clearInterval(this.#keepalive);
    this.#stopping.abort();
    this.#socket?.close();
    this.#setState("stopped");
  }
  #setState(state) {
    if (state === this.#state)
      return;
    this.#state = state;
    this.#options.onState(state);
  }
}
function sessionError(caught, source) {
  const code = isRecord(caught) && typeof caught.code === "string" ? caught.code : undefined;
  const message = caught instanceof Error ? caught.message : "Couldn't get an audio session from the backend.";
  return new SparkleAudioError(code ?? "audio.session_failed", message, source, caught);
}
function isRetryable(caught, code) {
  const status = isRecord(caught) && typeof caught.status === "number" ? caught.status : 0;
  return status === 0 || status === 408 || status === 429 || status >= 500 && code !== "audio.not_configured";
}

// src/browser.ts
async function recordAudio(conversationId, options) {
  if (!canRecordAudio()) {
    throw new SparkleAudioError("audio.unsupported", "This browser can't capture audio: it needs getUserMedia, AudioWorklet and WebSocket.");
  }
  const { mic = true, tab = false } = options.sources ?? {};
  if (!mic && !tab)
    throw new TypeError("Pick at least one of sources.mic and sources.tab.");
  const streams = [];
  const releaseStreams = () => {
    for (const { stream, owned } of streams)
      if (owned)
        stopTracks(stream);
  };
  try {
    if (tab)
      streams.push({ source: "remote", ...await tabStream(tab) });
    if (mic)
      streams.push({ source: "local", ...await micStream(mic) });
  } catch (error) {
    releaseStreams();
    throw error;
  }
  const context = new AudioContext;
  const nativeRate = context.sampleRate;
  const sampleRate = AUDIO_SAMPLE_RATES.find((rate) => rate === nativeRate) ?? 48000;
  try {
    const moduleUrl = URL.createObjectURL(new Blob([WORKLET_SOURCE], { type: "text/javascript" }));
    try {
      await context.audioWorklet.addModule(moduleUrl);
    } finally {
      URL.revokeObjectURL(moduleUrl);
    }
    await context.resume();
  } catch (error) {
    context.close();
    releaseStreams();
    throw new SparkleAudioError("audio.unsupported", "Couldn't start the audio worklet.", undefined, error);
  }
  const pipes = [];
  let state = "connecting";
  let paused = false;
  const onPageHide = () => {
    for (const pipe of pipes)
      pipe.socket.sendStop();
  };
  window.addEventListener("pagehide", onPageHide);
  const updateState = () => {
    for (const pipe of pipes)
      if (pipe.socket.state === "stopped")
        release(pipe);
    const states = pipes.map((pipe) => pipe.socket.state);
    const next = states.every((s) => s === "stopped") ? "stopped" : states.includes("reconnecting") ? "reconnecting" : states.includes("connecting") ? "connecting" : "live";
    if (next === "stopped") {
      window.removeEventListener("pagehide", onPageHide);
      if (context.state !== "closed")
        context.close();
    }
    if (next === state)
      return;
    state = next;
    options.onState?.(next);
  };
  for (const { source, stream, owned } of streams) {
    const input = context.createMediaStreamSource(stream);
    const node = new AudioWorkletNode(context, WORKLET_PROCESSOR, {
      numberOfInputs: 1,
      numberOfOutputs: 1,
      outputChannelCount: [1],
      processorOptions: {
        inputRate: nativeRate,
        outputRate: sampleRate,
        chunkSamples: chunkSamples(sampleRate)
      }
    });
    input.connect(node);
    node.connect(context.destination);
    const socket = new AudioSocket({
      source,
      session: () => options.getSession({
        conversationId,
        source,
        encoding: "linear16",
        sample_rate: sampleRate,
        ...options.language !== undefined && { language: options.language }
      }),
      open: (url) => new WebSocket(url),
      onInterim: (text) => options.onInterim?.(text, source),
      onTurn: (turn) => options.onTurn?.(turn, source),
      onError: (error) => options.onError?.(error),
      onState: updateState
    });
    node.port.addEventListener("message", (event) => socket.send(event.data));
    node.port.start();
    for (const track of stream.getAudioTracks()) {
      track.addEventListener("ended", () => void socket.stop(), { once: true });
    }
    pipes.push({ socket, stream, owned, node, input, released: false });
  }
  for (const pipe of pipes)
    pipe.socket.start();
  return {
    get state() {
      return state;
    },
    get paused() {
      return paused;
    },
    pause() {
      paused = true;
      for (const pipe of pipes)
        pipe.socket.pause();
    },
    resume() {
      paused = false;
      for (const pipe of pipes)
        pipe.socket.resume();
    },
    async stop() {
      await Promise.all(pipes.map((pipe) => pipe.socket.stop()));
    }
  };
}
function canRecordAudio() {
  return typeof navigator !== "undefined" && typeof navigator.mediaDevices?.getUserMedia === "function" && typeof AudioWorkletNode !== "undefined" && typeof WebSocket !== "undefined";
}
function release(pipe) {
  if (pipe.released)
    return;
  pipe.released = true;
  pipe.node.port.close();
  pipe.input.disconnect();
  pipe.node.disconnect();
  if (pipe.owned)
    stopTracks(pipe.stream);
}
function stopTracks(stream) {
  for (const track of stream.getTracks())
    track.stop();
}
async function micStream(mic) {
  if (mic !== true)
    return { stream: mic, owned: false };
  try {
    return { stream: await navigator.mediaDevices.getUserMedia({ audio: true }), owned: true };
  } catch (error) {
    throw captureError(error, "local");
  }
}
async function tabStream(tab) {
  if (tab !== true)
    return { stream: tab, owned: false };
  let stream;
  try {
    stream = await navigator.mediaDevices.getDisplayMedia({ audio: true, video: true });
  } catch (error) {
    throw captureError(error, "remote");
  }
  for (const track of stream.getVideoTracks()) {
    track.stop();
    stream.removeTrack(track);
  }
  if (stream.getAudioTracks().length === 0) {
    throw new SparkleAudioError("audio.no_tab_audio", 'The shared tab carries no audio. Share a browser tab and turn on "Share tab audio".', "remote");
  }
  return { stream, owned: true };
}
function captureError(error, source) {
  const name = error instanceof DOMException ? error.name : "";
  if (name === "NotAllowedError" || name === "SecurityError") {
    return new SparkleAudioError("audio.permission_denied", source === "local" ? "Microphone access was refused." : "Sharing a tab was refused or cancelled.", source, error);
  }
  if (name === "NotFoundError") {
    return new SparkleAudioError("audio.no_microphone", "No microphone was found.", source, error);
  }
  return new SparkleAudioError("audio.capture_failed", "Couldn't open the audio device.", source, error);
}
export {
  SparkleAudioError,
  canRecordAudio,
  recordAudio
};
