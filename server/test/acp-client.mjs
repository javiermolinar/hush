import { EventEmitter, once } from "node:events";
import { createConnection } from "node:net";

export async function acpDial(path) {
  const socket = createConnection(path);
  await once(socket, "connect");
  socket.setEncoding("utf8");
  const events = new EventEmitter();
  events.setMaxListeners(256);
  const frames = [];
  let partial = "", closed = false, next = 0;
  socket.on("data", text => {
    partial += text;
    for (;;) {
      const end = partial.indexOf("\n");
      if (end < 0) break;
      const frame = JSON.parse(partial.slice(0, end));
      partial = partial.slice(end + 1);
      frames.push(frame);
      events.emit("frame", frame);
    }
  });
  const ended = once(socket, "close").then(() => { closed = true; events.emit("end"); });
  ended.catch(() => {});
  function wait(predicate) {
    const found = frames.find(predicate);
    if (found) return Promise.resolve(found);
    if (closed) return Promise.reject(new Error("ACP socket closed"));
    return new Promise((resolve, reject) => {
      const timeout = setTimeout(() => { cleanup(); reject(new Error("timed out awaiting ACP frame")); }, 8000);
      function cleanup() { clearTimeout(timeout); events.off("frame", on); events.off("end", end); }
      function on(frame) { if (predicate(frame)) { cleanup(); resolve(frame); } }
      function end() { cleanup(); reject(new Error("ACP socket closed")); }
      events.on("frame", on); events.on("end", end);
    });
  }
  return {
    socket, frames, ended, wait,
    close: () => socket.destroy(),
    notify(method, params) { socket.write(JSON.stringify({ jsonrpc: "2.0", method, params }) + "\n"); },
    call(method, params) {
      const id = ++next; // Numeric IDs exercise JSON-RPC rather than native IDs.
      socket.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
      return wait(frame => frame.id === id);
    },
    updates(sessionId) { return frames.filter(f => f.method === "session/update" && f.params?.sessionId === sessionId); },
  };
}

export function acpOK(frame) {
  if (frame.error) throw new Error(JSON.stringify(frame.error));
  return frame.result;
}
