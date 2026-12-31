"use strict";

document.querySelector(".refresh")?.addEventListener("click", () => location.reload());

const searchBox = document.querySelector("#search-box");
function filterRows() {
  const term = searchBox.value.trim().toLowerCase();
  const kind = document.querySelector("#kind")?.value;
  const status = document.querySelector("#status")?.value;
  const rows = document.querySelectorAll("[data-search]");
  let visible = 0;
  for (const row of rows) {
    const data = row.dataset;
    row.hidden = !data.search.toLowerCase().includes(term) ||
      Boolean(kind && kind !== data.kind) || Boolean(status && status !== data.status);
    if (!row.hidden) visible++;
  }
  document.querySelector("#empty").hidden = visible > 0 || !rows.length;
}
for (const field of document.querySelectorAll("#search-box, #status, #kind")) {
  field.addEventListener("input", filterRows);
}

if (searchBox) {
  filterRows();
  // History navigation can restore form values without emitting input.
  window.addEventListener("pageshow", () => setTimeout(filterRows, 0));
}

const feed = document.querySelector("#feed");
if (feed) watchOperations(feed);

function watchOperations(panel) {
  const {host, project} = panel.dataset;
  const live = document.querySelector("#live");
  const events = document.querySelector("#events");
  const error = document.querySelector('[role="alert"]');
  let loading = false;
  let pending = false;
  let canceling = false;
  let timer;
  let socket;

  function schedule(delay) {
    clearTimeout(timer);
    timer = setTimeout(refresh, delay);
  }

  async function refresh() {
    if (loading || canceling) {
      pending = true;
      return;
    }
    loading = true;
    pending = false;
    try {
      const response = await fetch(location.href, {cache: "no-store", signal: AbortSignal.timeout(90000)});
      if (response.status === 401) return location.replace("/login");
      if (!response.ok) throw new Error();
      const doc = new DOMParser().parseFromString(await response.text(), "text/html");
      const updated = doc.querySelector("#feed");
      if (!updated || updated.dataset.project !== project || updated.dataset.host !== host) {
        location.reload();
        return;
      }
      if (!canceling) panel.replaceChildren(...updated.childNodes);
      live.textContent = socket?.readyState === WebSocket.OPEN ? "Live" : "Auto-refresh";
    } catch {
      panel.replaceChildren();
      events.replaceChildren();
      live.textContent = "Unavailable · retrying";
    } finally {
      loading = false;
      schedule(pending ? 250 : 5000);
    }
  }

  function connect() {
    const url = new URL("/ws/events", location.href);
    url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
    url.search = new URLSearchParams({host_id: host, project});
    socket = new WebSocket(url);
    socket.onopen = () => schedule(0);
    socket.onmessage = ({data}) => {
      const msg = JSON.parse(data);
      if (msg.host_id !== host) return;
      const line = document.createElement("li");
      line.textContent = new Date(msg.timestamp).toLocaleTimeString() + " · " + msg.type;
      if (!events.querySelector("[data-event]")) events.replaceChildren();
      line.dataset.event = msg.type;
      events.prepend(line);
      if (events.childElementCount > 30) events.lastElementChild.remove();
      if (!pending) {
        pending = true;
        schedule(250);
      }
    };
    socket.onclose = () => {
      live.textContent = "Auto-refresh";
      setTimeout(connect, 10000);
    };
  }

  panel.addEventListener("click", async (event) => {
    const button = event.target.closest("[data-cancel]");
    if (!button || canceling) return;
    canceling = true;
    button.disabled = true;
    error.textContent = "";
    try {
      const me = await fetch("/api/v1/auth/me", {signal: AbortSignal.timeout(15000)});
      if (me.status === 401) return location.replace("/login");
      if (!me.ok) throw new Error();
      const {data} = await me.json();
      const path = "/api/v1/hosts/" + encodeURIComponent(host) + "/operations/" +
        encodeURIComponent(button.dataset.cancel) + "/cancel?" + new URLSearchParams({project});
      // Allow sequential discovery, project validation, hub readiness and
      // cancellation requests to finish. Never automatically replay this POST.
      const result = await fetch(path, {
        method: "POST", headers: {"X-CSRF-Token": data.csrf_token},
        signal: AbortSignal.timeout(130000),
      });
      if (!result.ok) error.textContent = result.status === 409 ?
        "This operation can no longer be canceled." : "Cancellation was denied or failed.";
    } catch {
      error.textContent = "Could not confirm cancellation. Check the updated status.";
    } finally {
      canceling = false;
      schedule(0);
    }
  });
  schedule(5000);
  connect();
}
