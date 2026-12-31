"use strict";

(() => {
  const {host, project, instance} = document.body.dataset;
  const api = "/api/v1/hosts/" + encodeURIComponent(host);
  const views = "/hosts/" + encodeURIComponent(host);
  const instancePath = "/instances/" + encodeURIComponent(instance);
  const detailPath = name => "/instances/" + encodeURIComponent(name) + (name === "new" ? "/detail" : "");
  const alert = document.querySelector('main > [role="alert"]');
  const tracking = document.querySelector("#tracking");
  const wizard = document.querySelector("#wizard");
  const dialog = document.querySelector("#guard");
  const query = selected => "?" + new URLSearchParams({project: selected});

  function options() {
    return {mode: "same-origin", redirect: "error", signal: AbortSignal.timeout(90000)};
  }

  async function responseData(res) {
    if (res.status === 401) location.replace("/login");
    if (!res.ok) {
      const error = new Error(({
        400: "Check the settings and confirmation text.",
        401: "Sign in again.",
        403: "Access denied or confirmation expired. Check your permissions and try again.",
        404: "Resource not found.",
        409: "The requested change conflicts with the current state.",
        412: "The instance changed. Refresh before trying again.",
        503: "The event stream or audit log is unavailable.",
      })[res.status] || "Request failed. Check Operations before retrying.");
      error.status = res.status;
      throw error;
    }
    const {data} = await res.json();
    if (res.status !== 202) return data;

    // The API returns an identifier, never a URL to follow. Accept one
    // opaque segment and bind polling to the host that accepted the POST.
    if (data.host_id !== host || !/^[A-Za-z0-9_-]{1,128}$/.test(data.operation?.id ?? "")) {
      throw new Error("Invalid accepted operation");
    }
    const endpoint = api + "/operations/" + data.operation.id + query(data.project);
    return {...data, pollStatus: async () => responseData(await fetch(endpoint, options()))};
  }

  async function mutationOptions(body, method = "POST") {
    const me = await responseData(await fetch("/api/v1/auth/me", options()));
    return {
      ...options(), method,
      headers: {"Content-Type": "application/json", "X-CSRF-Token": me.csrf_token},
      body: JSON.stringify(body),
    };
  }

  function message(error) {
    return error.status ? error.message : "Result unknown. Check Operations before retrying.";
  }

  // Poll only the returned operation. A lost response must never replay a mutation.
  function track({operation, project: selected, pollStatus}, destination) {
    const title = tracking.querySelector("#outcome");
    const bar = tracking.querySelector("progress");
    const link = tracking.querySelector("#result-link");
    tracking.querySelector("#operations").href = views + "/operations" + query(selected);
    tracking.querySelector("#operation-id").textContent = operation.id;
    tracking.hidden = false;
    tracking.scrollIntoView({block: "nearest"});
    link.hidden = true;
    const status = {200: "Completed", 400: "Failed", 401: "Canceled"};
    let failures = 0;
    function update(op) {
      if (op.status_code === 200) bar.value = 100;
      else if (typeof op.progress === "number") bar.value = op.progress;
      else bar.removeAttribute("value");
      const final = status[op.status_code];
      title.textContent = final || (op.status || "In progress") +
        (bar.hasAttribute("value") ? " · " + bar.value + "%" : "");
      if (final) {
        if (op.status_code === 200) {
          link.href = destination;
          link.hidden = false;
        } else {
          bar.hidden = true;
          unlock();
        }
        return;
      }
      setTimeout(poll, 1500);
    }
    async function poll() {
      try {
        const op = await pollStatus();
        failures = 0;
        update(op);
      } catch (error) {
        if ([401, 403].includes(error.status) || ++failures >= 5) {
          bar.hidden = true;
          title.textContent = "Outcome unknown · check Operations";
          return;
        }
        title.textContent = "Waiting for a status update…";
        setTimeout(poll, 3000);
      }
    }
    bar.hidden = false;
    update(operation);
  }

  function unlock() {
    if (wizard) wizard.inert = false;
    else document.querySelectorAll("#actions [data-busy]").forEach(b => {
      b.disabled = false;
      delete b.dataset.busy;
    });
  }

  if (wizard) setupWizard();

  function setupWizard() {
    const fields = wizard.elements;
    const panels = [...wizard.querySelectorAll("fieldset")];
    const steps = document.querySelectorAll(".step");
    const back = document.querySelector("#back");
    const submit = wizard.querySelector('[type="submit"]');
    let index = 0;
    const value = key => fields.namedItem(key).value.trim();
    fields.host.addEventListener("change", () => {
      location.assign("/hosts/" + encodeURIComponent(value("host")) + "/instances/new");
    });
    function imageFields() {
      for (const label of wizard.querySelectorAll("[data-image]")) {
        const type = label.dataset.image;
        label.hidden = type === "remote" ? value("source") === "local" : value("source") !== type;
        label.querySelector("input,select").disabled = label.hidden;
      }
    }
    fields.source.addEventListener("change", imageFields);
    imageFields();

    function settings() {
      const remote = value("source");
      const source = remote === "local" ? {type: "image", fingerprint: value("fingerprint")} : {
        type: "image", mode: "pull", alias: value("alias"),
        server: remote === "custom" ? value("server") : remote,
        protocol: remote === "custom" ? value("protocol") : "simplestreams",
      };
      return {
        name: value("instance"), type: value("kind"), source,
        profiles: value("profiles").split(",").map(x => x.trim()).filter(Boolean),
        cpu: Number(value("cpu")), memory_mib: Number(value("memory")),
        disk_gib: Number(value("disk")), pool: value("pool"), network: value("network"),
      };
    }

    function review() {
      const out = document.querySelector("#review");
      out.replaceChildren();
      const s = settings();
      const summary = {
        Host: host, Project: value("project"), Name: s.name, Type: s.type,
        Image: s.source.fingerprint || s.source.alias, Server: s.source.server || "Local",
        Protocol: s.source.protocol || "Local", Profiles: s.profiles.join(", ") || "None",
        CPU: s.cpu || "Inherited", Memory: s.memory_mib ? s.memory_mib + " MiB" : "Inherited",
        Disk: s.disk_gib ? s.disk_gib + " GiB" : "Inherited", Pool: s.pool || "Inherited",
        Network: s.network || "Inherited",
      };
      for (const [label, text] of Object.entries(summary)) {
        const pair = document.createElement("div");
        const term = document.createElement("dt");
        const data = document.createElement("dd");
        term.textContent = label;
        data.textContent = text;
        pair.append(term, data);
        out.append(pair);
      }
    }
    function show(next) {
      index = next;
      panels.forEach((el, i) => el.hidden = i !== index);
      steps.forEach((el, i) => el.classList.toggle("step-primary", i <= index));
      back.disabled = index === 0;
      submit.textContent = index === 4 ? "Create instance" : "Continue →";
      if (index === 4) review();
      alert.textContent = "";
    }
    back.addEventListener("click", () => show(index - 1));
    wizard.addEventListener("submit", async event => {
      event.preventDefault();
      if (wizard.inert || value("host") !== host) return;
      fields.pool.required = Boolean(value("disk"));
      for (const input of panels.at(index).querySelectorAll("input,select")) {
        if (!input.reportValidity()) return;
      }
      if (index < 4) return show(index + 1);
      wizard.inert = true;
      alert.textContent = "";
      const selected = value("project");
      const body = settings();
      try {
        const init = await mutationOptions(body);
        const result = await responseData(await fetch(api + "/instances" + query(selected), init));
        track(result, views + detailPath(body.name) + query(selected));
      } catch (error) {
        alert.textContent = message(error);
        unlock();
      }
    });
  }

  if (!dialog) return;
  const form = dialog.querySelector("form");
  const prompt = dialog.querySelector("#prompt");
  const input = prompt.querySelector("input");
  const confirm = form.querySelector('[type="submit"]');
  const cancel = form.querySelector('[type="button"]');
  const failure = dialog.querySelector("#guard-error");
  const target = host + "/" + instance;
  let action, snapshot;
  const consequences = new Map(Object.entries({
    start: "Start this instance.", stop: "Request a graceful shutdown.",
    restart: "Running services will be interrupted.",
    "force-stop": "Power off immediately. Unsaved changes may be lost.",
    restore: "Replace the current instance data with this snapshot.",
    create: "Save a snapshot of the current instance.",
    delete: "This permanently removes the selected resource.",
  }));
  const labels = new Map(Object.entries({
    start: "Start", stop: "Stop", restart: "Restart", "force-stop": "Force stop",
    restore: "Restore snapshot", create: "Create snapshot", delete: "Delete",
  }));
  for (const button of document.querySelectorAll("[data-action]")) {
    button.addEventListener("click", () => {
      action = button.dataset.action;
      snapshot = button.dataset.snapshot || "";
      const critical = action === "delete";
      const text = critical ? "Delete " + (snapshot ? "snapshot" : "instance") : labels.get(action);
      dialog.querySelector("h2").textContent = text;
      dialog.querySelector("#consequence").textContent = consequences.get(action);
      dialog.querySelector("#subject").textContent = target + (snapshot ? " · " + snapshot : "") + " · " + project;
      failure.textContent = "";
      prompt.hidden = !critical && action !== "create";
      prompt.querySelector("span").textContent = critical ? "Type " + target + " to confirm" : "Snapshot name";
      prompt.translate = false;
      input.value = "";
      input.required = !prompt.hidden;
      confirm.className = "btn " + (critical ? "danger" : ["force-stop", "restore"].includes(action) ? "warning" : "primary");
      confirm.textContent = text;
      confirm.disabled = critical;
      dialog.showModal();
      if (!prompt.hidden) input.focus();
    });
  }
  input.addEventListener("input", () => confirm.disabled = action === "delete" && input.value !== target);
  cancel.addEventListener("click", () => dialog.close());
  dialog.addEventListener("cancel", e => { if (form.inert) e.preventDefault(); });

  async function dispatch(typed) {
    const suffix = query(project);
    const base = api + instancePath;
    const resource = base + (snapshot ? "/snapshots/" + encodeURIComponent(snapshot) : "");
    if (action === "delete") {
      const init = await mutationOptions({
        action: snapshot ? "snapshot.delete" : "instance.delete", target, snapshot,
      });
      const proof = await responseData(await fetch(api + "/confirm-tokens" + suffix, init));
      const remove = await mutationOptions({confirm_target: typed, confirm_token: proof.confirm_token}, "DELETE");
      return responseData(await fetch(resource + suffix, remove));
    }
    if (action === "create") {
      const init = await mutationOptions({name: typed});
      return responseData(await fetch(base + "/snapshots" + suffix, init));
    }
    if (action === "restore") {
      return responseData(await fetch(resource + "/restore" + suffix, await mutationOptions({})));
    }
    return responseData(await fetch(base + "/state" + suffix, await mutationOptions({action})));
  }

  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (form.inert || (action === "delete" && input.value !== target)) return;
    form.inert = true;
    failure.textContent = "";
    try {
      const result = await dispatch(input.value);
      dialog.close();
      document.querySelectorAll("#actions button:enabled").forEach(b => {
        b.dataset.busy = "true";
        b.disabled = true;
      });
      const path = action === "delete" && !snapshot ? "/instances" : detailPath(instance);
      track(result, views + path + query(project));
    } catch (error) {
      failure.textContent = message(error);
    } finally {
      form.inert = false;
    }
  });
})();
