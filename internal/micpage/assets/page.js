import { recordAudio } from "./sdk.js";

const token = location.hash.slice(1);
const element = (id) => document.getElementById(id);
const status = element("status");
const toggle = element("toggle");

function post(path, body = {}) {
  return fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Sparkle-Token": token },
    body: JSON.stringify(body),
  });
}

// One at a time, so the terminal prints turns in order and the end last.
let reports = Promise.resolve();
function report(body) {
  reports = reports.then(() => post("report", body)).catch(() => {});
  return reports;
}

function showError(error) {
  status.textContent = error.message;
  return report({ type: "error", code: error.code ?? "audio.failed", message: error.message });
}

let recording;
let over = false;

async function start(config) {
  toggle.disabled = true;
  status.textContent = "Waiting for your permission…";
  let failed = false;
  try {
    recording = await recordAudio("", {
      sources: { mic: true, tab: config.tab },
      getSession: async (request) => {
        const response = await post("session", request);
        const body = await response.json();
        if (response.ok) return body;
        throw Object.assign(new Error(body.detail), { status: body.status, code: body.code });
      },
      onInterim: (text, source) => {
        element(source).textContent = text;
      },
      onTurn: (turn, source) => {
        element(source).textContent = "";
        const line = document.createElement("li");
        line.textContent = `${turn.speaker.name ?? turn.speaker.key}: ${turn.text}`;
        element("turns").append(line);
        void report({ type: "turn", turn });
      },
      onError: (error) => {
        failed = true;
        void showError(error);
      },
      onState: (state) => {
        if (state === "live") status.textContent = "Listening. Moments appear in the terminal.";
        if (state === "reconnecting") status.textContent = "Reconnecting…";
        if (state === "stopped") finish(failed ? status.textContent : "Stopped. You can close this tab.");
      },
    });
  } catch (error) {
    // No device, or no permission for it: nothing has started, so they can try again.
    void showError(error);
    toggle.disabled = false;
    return;
  }
  // The terminal stopped it while they were still choosing.
  if (over) {
    void recording.stop();
    return;
  }
  toggle.textContent = "Stop";
  toggle.disabled = false;
  toggle.onclick = stop;
}

async function stop() {
  toggle.disabled = true;
  status.textContent = "Finishing the last words…";
  if (recording) await recording.stop();
  else finish("Stopped. You can close this tab.");
}

function finish(message) {
  if (over) return;
  over = true;
  toggle.hidden = true;
  status.textContent = message;
  void report({ type: "stopped" });
}

// Open for as long as the command runs. It also ends when the command is killed, and a microphone
// nobody reads must not stay open.
async function followTerminal(response) {
  const reader = response.body.getReader();
  try {
    await reader.read();
  } catch {
    // The connection broke: the same as its end.
  }
  if (!over) await stop();
}

try {
  const response = await post("config");
  if (!response.ok) throw new Error(await response.text());
  const config = await response.json();
  element("hint").hidden = !config.tab;
  status.textContent = config.tab
    ? "Click Start, pick the meeting's tab, then allow the microphone."
    : "Click Start and allow the microphone.";
  toggle.onclick = () => start(config);
  toggle.disabled = false;
  void followTerminal(await post("control"));
} catch {
  status.textContent = "This page belongs to a `sparkle mic` that isn't running. Run it again.";
}
