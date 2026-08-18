// Live status refresh for the Admin dashboard and Simple Mode.
//
// Deliberately small and dependency-free: it polls the same local API a
// human could curl, and updates a handful of elements in place. If the fetch
// fails — the service is restarting, say — the page keeps showing the last
// known state and quietly retries, rather than blanking out.

(function () {
  "use strict";

  var nodes = {
    state: document.querySelector("[data-live=state]"),
    title: document.querySelector("[data-live=title]"),
    program: document.querySelector("[data-live=program]"),
    position: document.querySelector("[data-live=position]"),
    progress: document.querySelector("[data-live=progress]"),
    itemIndex: document.querySelector("[data-live=item-index]")
  };

  // Nothing to update on this page.
  if (!nodes.state && !nodes.title) return;

  var STATE_LABELS = {
    playing: "Playing",
    paused: "Paused",
    stopped: "Stopped",
    error: "Problem"
  };

  var STATE_CLASSES = {
    playing: "ok",
    paused: "warn",
    stopped: "idle",
    error: "bad"
  };

  function clock(seconds) {
    if (!isFinite(seconds) || seconds < 0) return "0:00";
    var total = Math.floor(seconds);
    var mins = Math.floor(total / 60);
    var secs = total % 60;
    return mins + ":" + (secs < 10 ? "0" : "") + secs;
  }

  function apply(playback) {
    if (nodes.state) {
      nodes.state.textContent = STATE_LABELS[playback.state] || playback.state;
      nodes.state.className = "pill " + (STATE_CLASSES[playback.state] || "idle");
    }
    if (nodes.title) {
      nodes.title.textContent = playback.media_name || "Nothing is playing";
    }
    if (nodes.program) {
      nodes.program.textContent = playback.program_name || "No program selected";
    }
    if (nodes.itemIndex && playback.item_count > 0) {
      nodes.itemIndex.textContent = (playback.item_index + 1) + " of " + playback.item_count;
    }
    if (nodes.position) {
      nodes.position.textContent = playback.duration_seconds
        ? clock(playback.position_seconds) + " / " + clock(playback.duration_seconds)
        : clock(playback.position_seconds);
    }
    if (nodes.progress) {
      var pct = playback.duration_seconds
        ? Math.min(100, (playback.position_seconds / playback.duration_seconds) * 100)
        : 0;
      nodes.progress.style.width = pct + "%";
    }
  }

  var failures = 0;

  function poll() {
    fetch("/api/v1/playback", { headers: { Accept: "application/json" } })
      .then(function (res) {
        if (!res.ok) throw new Error("status " + res.status);
        return res.json();
      })
      .then(function (playback) {
        failures = 0;
        apply(playback);
      })
      .catch(function () {
        // Back off after repeated failures so a restarting service is not
        // hammered, but never stop entirely.
        failures = Math.min(failures + 1, 6);
      })
      .finally(function () {
        setTimeout(poll, 2000 * (failures > 2 ? failures : 1));
      });
  }

  poll();
})();
