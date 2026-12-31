const form = document.querySelector("form[data-csrf]");
const alertBox = document.querySelector('[role="alert"]');

form?.addEventListener("submit", async (event) => {
  event.preventDefault();
  const button = form.querySelector("button");
  button.disabled = true;
  try {
    const response = await fetch(form.action, {
      method: "POST",
      headers: {"Content-Type": "application/json", "X-CSRF-Token": form.dataset.csrf},
      body: JSON.stringify(Object.fromEntries(new FormData(form))),
    });
    if (response.ok) return location.replace("/");
    alertBox.textContent = ({
      401: "Incorrect username or password.",
      403: "Reload the page to refresh your sign-in token.",
      429: "Too many attempts. Try again in a minute.",
    })[response.status] || "Unable to sign in.";
  } catch {
    alertBox.textContent = "Could not reach the server.";
  } finally {
    button.disabled = false;
  }
});

document.querySelector("#logout")?.addEventListener("click", async () => {
  try {
    const me = await fetch("/api/v1/auth/me");
    if (me.status === 401) return location.replace("/login");
    const {data} = await me.json();
    const result = await fetch("/api/v1/auth/logout", {
      method: "POST", headers: {"X-CSRF-Token": data.csrf_token},
    });
    if (result.ok || result.status === 401) return location.replace("/login");
  } catch {
    // Keep the page visible until the server confirms logout.
  }
  alertBox.textContent = "Sign out failed. Please retry.";
});
