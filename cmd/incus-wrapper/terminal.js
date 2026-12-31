"use strict";

(() => {
  const {host, project, instance} = document.body.dataset;
  const path = "/api/v1/hosts/" + encodeURIComponent(host) + "/instances/" +
    encodeURIComponent(instance) + "/exec-session?" + new URLSearchParams({project});
  const panel = document.querySelector("#pty");
  const button = document.querySelector("#connect");
  const mode = document.querySelector("#mode");
  const status = document.querySelector("#connection");
  const warning = document.querySelector("#idle");
  const encoder = new TextEncoder();
  const term = new window.Terminal({
    cursorBlink: true, disableStdin: true, fontSize: 15,
    theme: {background: "#101524", foreground: "#e6edff", cursor: "#c4b5fd"},
  });
  const fit = new window.FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(panel);
  fit.fit();
  new ResizeObserver(() => fit.fit()).observe(panel);

  let socket;
  let idle, idleTimer, handshake;
  function activity() {
    clearTimeout(idleTimer);
    warning.textContent = "";
    const lead = Math.min(60000, idle / 5);
    idleTimer = setTimeout(() => {
      warning.textContent = "Idle timeout in " + Math.ceil(lead / 1000) + " seconds. Send input to stay connected.";
    }, idle - lead);
  }

  function disconnected(reason) {
    clearTimeout(handshake);
    clearTimeout(idleTimer);
    warning.textContent = "";
    term.options.disableStdin = true;
    socket = null;
    status.textContent = reason;
    mode.disabled = false;
    button.disabled = false;
    button.textContent = "Reconnect";
  }

  function send(data) {
    if (socket?.readyState !== WebSocket.OPEN) return;
    if (socket.bufferedAmount > 1024 * 1024) {
      socket.close();
      return;
    }
    socket.send(data);
    activity();
  }
  function write(bytes) {
    for (let i = 0; i < bytes.length; i += 32768) send(bytes.subarray(i, i + 32768));
  }
  term.onData(text => write(encoder.encode(text)));
  term.onBinary(text => write(Uint8Array.from(text, c => c.charCodeAt(0))));
  function resize() {
    send(JSON.stringify({type: "resize", cols: term.cols, rows: term.rows}));
  }
  term.onResize(resize);

  async function connect() {
    button.disabled = true;
    mode.disabled = true;
    status.textContent = "Connecting…";
    try {
      // Drain the previous write queue and reset the parser with stdin disabled.
      // Do this before issuing the short-lived attachment ticket.
      await new Promise(resolve => term.write("\x18\x1bc", resolve));
      const me = await fetch("/api/v1/auth/me", {signal: AbortSignal.timeout(15000)});
      if (me.status === 401) return location.replace("/login");
      if (!me.ok) throw new Error();
      const user = (await me.json()).data;
      const result = await fetch(path, {
        method: "POST", signal: AbortSignal.timeout(15000),
        headers: {"Content-Type": "application/json", "X-CSRF-Token": user.csrf_token},
        body: JSON.stringify({type: mode.value}),
      });
      if (result.status === 429) return disconnected("Session limit reached");
      if (!result.ok) return disconnected("Session unavailable");
      const {data} = await result.json();
      idle = data.idle_timeout_ms;
      const url = new URL("/ws/sessions/" + encodeURIComponent(data.session_id), location.href);
      url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
      const current = new WebSocket(url);
      socket = current;
      current.binaryType = "arraybuffer";
      handshake = setTimeout(() => current.close(), 15000);
      current.onopen = () => {
        clearTimeout(handshake);
        term.clear();
        term.options.disableStdin = false;
        status.textContent = "Connected · " + mode.value;
        button.textContent = "Disconnect";
        button.disabled = false;
        fit.fit();
        resize();
        term.focus();
      };
      let pendingBytes = 0;
      let reason = "Disconnected";
      current.onmessage = event => {
        if (current.readyState !== WebSocket.OPEN || !(event.data instanceof ArrayBuffer)) return;
        const bytes = event.data.byteLength;
        if (pendingBytes + bytes > 4 * 1024 * 1024) {
          reason = "Disconnected · output too fast";
          current.close();
          return;
        }
        pendingBytes += bytes;
        term.write(new Uint8Array(event.data), () => { pendingBytes -= bytes; });
      };
      current.onclose = () => disconnected(reason);
    } catch (error) {
      disconnected(error.name === "TimeoutError" ? "Connection timed out" : "Connection failed");
    }
  }

  button.addEventListener("click", () => {
    if (!socket) return connect();
    button.disabled = true;
    send(JSON.stringify({type: "close"}));
    socket.close();
  });
  window.addEventListener("pagehide", () => socket?.close());
})();
