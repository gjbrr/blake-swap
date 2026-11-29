"use strict";

/*
 * Page bootstrap: module startup, the boot gate, and the transport.
 *
 * It has five jobs:
 *
 *   1. drive the boot overlay from real events, not a timer;
 *   2. start the page wasm instance and the service worker's;
 *   3. define __tinylink_post so Go can send;
 *   4. hand every inbound message to __tinylink_deliver, which Go installs;
 *   5. open the app once the channel has actually been proven.
 *
 * It deliberately contains no application protocol knowledge. Kinds,
 * envelopes and dispatch live in pkg/proto and the Go domains, so the two
 * instances cannot drift from each other.
 *
 * The boot gate's completion condition is the one that matters: the greeting
 * has been rendered, which is only possible if the loader, both wasm modules,
 * the worker domain, and the link are all working. A step list that turns green
 * on timers would prove nothing.
 */
(() => {
  /*
   * ---------------------------------------------------------------- head ---
   *
   * The chip reports whether this browser is following a two-chain head, and the
   * label - "single" or the head's name - is the page's statement about which
   * wallet it is showing. The head is configured in the page itself, so the
   * server-injected label is only one of the two sources; the other is the
   * worker's own answer that the head is built.
   *
   * Two origins on one machine are two participants. The server injects the
   * label; this only displays it, so the operator can tell the panes apart and
   * a screenshot of one pane says which side it is.
   */
  const headConfig = (() => {
    const raw = window.__BLAKE_SWAP_HEAD__;

    if (!raw) return null;
    if (typeof raw === "string") return { name: raw };

    return raw;
  })();

  const head = (headConfig && headConfig.name ? String(headConfig.name) : "").trim();

  const setHeadChip = (label) => {
    const chip = document.getElementById("head-chip");

    if (!chip) return;

    chip.textContent = label;
    chip.className = label === "single" ? "pill" : "pill state-ok";
    document.title = "blake-swap · " + label;
  };

  if (head) setHeadChip(head);

  /*
   * A head configured in the page has no server-injected label, so the chip
   * would say "single" forever while the two chain wallets were live. The
   * worker marks data-head-configured when the build is done, and the chips
   * already rely on those markers, so this watches the same one.
   */
  const headChipWatch = new MutationObserver(() => {
    if (!document.body) return;
    if (document.body.dataset.headConfigured !== "true") return;
    if (document.body.dataset.headNamed === "true") return;

    document.body.dataset.headNamed = "true";
    setHeadChip(head || "head");
    headChipWatch.disconnect();
  });

  if (document.body) {
    headChipWatch.observe(document.body, { attributes: true, attributeFilter: ["data-head-configured"] });
  }

  /*
   * ------------------------------------------------------------ storage ---
   *
   * The vault and the head's IndexedDB stores are origin storage, and the
   * browser may evict origin storage under pressure. persist() asks it not to.
   * Chrome may answer without a prompt; Firefox may prompt; either answer is
   * shown rather than assumed, because "the keys survived last time" is not a
   * guarantee.
   */
  const storageChip = () => document.getElementById("storage-chip");

  const showStorage = (state) => {
    const chip = storageChip();

    if (!chip) return;

    chip.className = "pill " + (state === "persistent" ? "state-ok" :
      state === "unsupported" ? "state-bad" : "state-wait");
    chip.textContent = state;
  };

  const askPersistentStorage = async () => {
    if (!navigator.storage || typeof navigator.storage.persist !== "function") {
      document.body.dataset.storagePersisted = "unsupported";
      showStorage("unsupported");

      return "unsupported";
    }

    let granted = false;

    try {
      granted = await navigator.storage.persisted();
      granted = granted || await navigator.storage.persist();
    } catch (error) {
      console.warn("page: storage persist failed", error);
    }

    document.body.dataset.storagePersisted = granted ? "true" : "false";
    showStorage(granted ? "persistent" : "evictable");

    return granted ? "persistent" : "evictable";
  };

  // The answer is read once at load; the vault click asks again from a gesture.
  askPersistentStorage();

  /*
   * ----------------------------------------------------------------- pwa ---
   *
   * Installed or not is a fact about the window, not a setting: the manifest's
   * display mode is what the browser reports, and the app must not guess from a
   * user agent. The prompt is only offered when the browser fires
   * beforeinstallprompt, which it does when the app is actually installable.
   */
  const standalone =
    (window.matchMedia && window.matchMedia("(display-mode: standalone)").matches) ||
    window.navigator.standalone === true;

  document.body.dataset.standalone = standalone ? "true" : "false";

  /*
   * The installed app uses OPFS for its chain mirror. The worker URL carries the
   * choice because it must be fixed before the first chain store opens. A tab
   * can ask for the same backend with `?storage=opfs`, which is how the
   * headless proof exercises the installed app's path.
   */
  const requested = new URLSearchParams(window.location.search);

  const useOPFS =
    standalone || requested.get("storage") === "opfs" || requested.get("opfs") === "1";

  const installButton = document.getElementById("install-app");
  const installState = document.getElementById("install-state");

  if (standalone && installState) {
    installState.textContent = "installed";
  }

  let installPrompt = null;

  window.addEventListener("beforeinstallprompt", (event) => {
    // Chrome would otherwise show its own mini-infobar; the app's button is the
    // one that explains what gets cached.
    event.preventDefault();
    installPrompt = event;

    if (installButton) installButton.hidden = false;
  });

  window.addEventListener("appinstalled", () => {
    installPrompt = null;

    if (installButton) installButton.hidden = true;
    if (installState) installState.textContent = "installed";
  });

  if (installButton) {
    installButton.addEventListener("click", async () => {
      if (!installPrompt) return;

      installPrompt.prompt();

      try {
        await installPrompt.userChoice;
      } catch (error) {
        console.warn("page: install prompt failed", error);
      }

      installPrompt = null;
      installButton.hidden = true;
    });
  }

  /*
   * A chain snapshot is read here, in JavaScript, and handed to Go as base64
   * text. The read is asynchronous and a 5 MB file is a normal one; doing it in
   * the page's Go file reader blocks that instance for reasons the browser
   * decides, while a promise in this script does not block the page at all. Go
   * reads the global when the confirmation is accepted.
   */
  const chainFile = document.getElementById("chain-import-file");

  if (chainFile) {
    chainFile.addEventListener("change", async () => {
      window.__BLAKE_SWAP_CHAIN_FILE__ = "";
      document.body.dataset.chainFileReady = "false";

      const file = chainFile.files && chainFile.files[0];

      if (!file) return;

      try {
        // The snapshot file is base64 text already; reading it as text is the
        // whole job. Decoding happens once, in the worker.
        const text = await file.text();

        window.__BLAKE_SWAP_CHAIN_FILE__ = text;
        document.body.dataset.chainFileReady = "true";
        document.body.dataset.chainFileBytes = String(text.length);
      } catch (error) {
        console.warn("page: the snapshot file could not be read", error);
        document.body.dataset.chainFileReady = "false";
      }
    });
  }

  /*
   * The service worker caches the shell so an installed window opens offline.
   * It is registered after load so it cannot delay the boot gate, and a browser
   * without service workers (or a page served over plain http from a non-local
   * host) simply runs without one.
   */
  if ("serviceWorker" in navigator && window.isSecureContext) {
    window.addEventListener("load", () => {
      navigator.serviceWorker
        .register("sw.js", { scope: "./" })
        .catch((error) => console.warn("page: service worker not registered", error));
    });
  }

  /*
   * ---------------------------------------------------------------- boot ---
   */
  const boot = (() => {
    const root = document.getElementById("boot");
    const title = document.getElementById("boot-title");
    const detail = document.getElementById("boot-detail");
    const spinner = document.getElementById("boot-spinner");
    const continueButton = document.getElementById("boot-continue");
    const steps = new Map(
      Array.from(document.querySelectorAll("[data-step]")).map((li) => [li.dataset.step, li]),
    );

    const set = (step, state, text) => {
      const li = steps.get(step);
      if (!li) return;

      li.className = "step step-" + state;

      const label = li.querySelector(".step-text");
      if (label && text) label.textContent = text;
    };

    const say = (text) => {
      if (detail) detail.textContent = text;
    };

    let done = false;

    const complete = () => {
      if (done) return;
      done = true;

      for (const step of steps.keys()) set(step, "done");

      if (title) title.textContent = "ready";
      say("both wasm instances are running");

      // The headless check asserts this rather than the overlay's opacity.
      document.body.dataset.bootComplete = "true";

      root.classList.add("boot-done");

      // Remove it from the accessibility tree and from hit testing once the
      // fade has finished.
      setTimeout(() => {
        root.hidden = true;
      }, 450);
    };

    const fail = (text) => {
      if (done) return;

      root.classList.add("boot-failed");

      if (title) title.textContent = "could not start";
      say(text);

      if (spinner) spinner.hidden = true;

      // Failing closed would strand a user with no way to see what the app
      // knows. Offer the app, without pretending the boot succeeded.
      if (continueButton) {
        continueButton.hidden = false;
        continueButton.addEventListener("click", () => {
          root.hidden = true;
        });
      }
    };

    // The loader is inline and blocking, so by the time this runs it is
    // available. Nothing else has happened yet.
    set("loader", "done", "wasm loader");

    return { set, say, complete, fail };
  })();

  const trace = (text) => {
    const el = document.getElementById("trace");
    if (el) el.textContent += text + "\n";
  };

  const status = (id, text, state) => {
    const el = document.getElementById(id);
    if (!el) return;
    el.textContent = text;
    el.classList.remove("state-wait", "state-ok", "state-bad");
    el.classList.add(state || "state-wait");
  };

  /*
   * ------------------------------------------------------- message queue ---
   *
   * Messages can arrive before the Go runtime has finished starting (the
   * worker module compiles after the Worker object exists). Queue them rather
   * than dropping: the worker's readiness announcement can legitimately beat
   * the page's deliver hook.
   */
  const pending = [];
  let deliver = null;

  const drain = () => {
    while (pending.length > 0 && deliver) {
      deliver(pending.shift());
    }
  };

  /*
   * ---------------------------------------------------------------- worker ---
   */
  boot.set("worker", "active");

  let worker;
  try {
    // The installed app keeps a recoverable copy of chain data in OPFS, and the
    // backend is chosen from the worker URL so it is fixed before the first
    // chain store opens. A tab keeps IndexedDB only.
    worker = new Worker("worker.js" + (useOPFS ? "?storage=opfs" : ""));
  } catch (err) {
    status("worker-status", "worker failed to start", "state-bad");
    boot.fail("the browser refused to create the service worker: " + err);
    return;
  }

  /*
   * The transport is typed: an envelope is a JSON object. Anything else on
   * this channel is bootstrap noise, and handing it to the link makes Go log a
   * decode error that looks exactly like a protocol bug. Drop it here instead.
   */
  const isEnvelope = (data) => typeof data === "string" && data.startsWith("{");

  worker.onmessage = (event) => {
    if (!isEnvelope(event.data)) {
      const note = "page: dropped a non-envelope message: " + String(event.data).slice(0, 80);
      trace(note);
      console.warn(note);
      return;
    }

    if (deliver) {
      deliver(event.data);
    } else if (pending.length < 64) {
      pending.push(event.data);
    } else {
      trace("page: early-message queue full, dropped one");
      console.warn("page: early-message queue full, dropped one");
    }
  };

  globalThis.__tinylink_trace = trace;

  worker.onerror = (event) => {
    status("worker-status", "worker error: " + (event.message || "unknown"), "state-bad");
    boot.fail("the worker module failed: " + (event.message || "unknown"));
    console.error("page: worker error:", event);
  };

  /*
   * The transport hook Go calls. It must exist before the wasm module starts
   * sending, which is why it is defined before instantiation.
   */
  globalThis.__tinylink_post = (text) => worker.postMessage(text);

  document.getElementById("ping").addEventListener("click", () => {
    if (globalThis.__tinylink_ui) {
      globalThis.__tinylink_ui("ping");
    }
  });

  /*
   * Every control that carries data-uicmd sends that command to the page
   * domain. One listener rather than one per button, so a new panel is markup
   * plus a Go case and nothing else.
   */
  document.addEventListener("click", (event) => {
    const target = event.target.closest("[data-uicmd]");
    if (!target || !globalThis.__tinylink_ui) return;

    // A vault create/unlock is a user gesture, which is the best moment to
    // ask for persistent origin storage: the keys are about to be written.
    if (target.dataset.uicmd === "vault-create" || target.dataset.uicmd === "vault-unlock") {
      askPersistentStorage();
    }

    globalThis.__tinylink_ui(target.dataset.uicmd);
  });

  /*
   * ------------------------------------------------------- stuck-command ---
   *
   * A command whose answer never arrives leaves the working veil up with nothing
   * to lower it: the veil is raised for the document and only a result clears it.
   * A spinner that cannot end is a lie, so after 30 seconds the veil says what it
   * is waiting for and offers a way out, and the same sentence goes to the trace
   * because a lost result is the fault worth fixing.
   */
  const STUCK_MS = 30000;

  /* veilSince is when the current veil went up, or 0 when the page is not covered. */
  let veilSince = 0;

  const watchStuck = () => {
    const body = document.body;
    const text = document.getElementById("working-text");

    /*
     * The clock starts when the veil goes up, not when the document loaded.
     *
     * It used to be a single timestamp set on the first command that overran, and the
     * "stuck" flag was never cleared, so from then on every command was announced as
     * un-answered thirty seconds into the page's life - including commands that had already
     * finished. That reads as a fault in the worker and hides the real one.
     */
    if (!body || body.dataset.working !== "true") {
      veilSince = 0;

      if (text && text.dataset.stuck) delete text.dataset.stuck;

      return;
    }

    if (!veilSince) veilSince = Date.now();

    const waited = Date.now() - veilSince;
    const command = body.dataset.workingCommand || "a command";

    if (waited > STUCK_MS && text && !text.dataset.stuck) {
      text.dataset.stuck = "true";
      text.textContent = "still waiting for " + command;
      trace("page: no answer for " + command + " after " + STUCK_MS + "ms");
      console.warn("page: no answer for " + command + " after " + STUCK_MS + "ms");
    }

    // The veil holds the whole document, so its own cancel control cannot be clicked. After
    // twice the timeout the page stops waiting on its own and says so.
    if (waited > STUCK_MS * 2) {
      console.warn("page: giving up on " + command + "; the page is idle again");
      trace("page: gave up on " + command);
      veilSince = 0;

      if (globalThis.__tinylink_ui) {
        globalThis.__tinylink_ui("dismiss-busy");
      }
    }
  };

  setInterval(watchStuck, 2000);

  /*
   * ?autoping=N clicks the button N times shortly after the app opens. It
   * exists so the headless check can exercise the UI command channel and a
   * second round trip without a browser driver.
   */
  const autoping = Number(new URLSearchParams(location.search).get("autoping") || 0);

  /*
   * ?vaulttest=1 clicks the encrypted self-test once the app is running. The
   * check asserts data-vault-verified afterwards, so a browser that cannot run
   * the encrypted round trip fails loudly instead of showing an empty panel.
   */
  /*
   * ?headauto=0 turns the automatic head connect off. A head configuration
   * injected by the server is the two-origin demo's own fixture: the panes are
   * meant to come up with their chains already connected, and the Connect head
   * button stays for the case where the fields are typed by hand.
   */
  const headauto = new URLSearchParams(location.search).get("headauto") !== "0";

  if (headConfig && headConfig.btc_peer && headConfig.blake_peer &&
      headConfig.btc_phrase && headConfig.blake_phrase) {
    const fill = (id, value) => {
      const field = document.getElementById(id);
      if (field && value) field.value = value;
    };

    fill("head-btc-phrase", headConfig.btc_phrase);
    fill("head-blake-phrase", headConfig.blake_phrase);
    fill("head-btc-peer", headConfig.btc_peer);
    fill("head-blake-peer", headConfig.blake_peer);
    fill("head-network", headConfig.network);
    fill("head-hrp", headConfig.hrp);
  }

  if (headauto) {
    // The head needs the vault's identity and relay list, so the automatic
    // connect waits for the one-time setup instead of racing it. The click is
    // repeated until the page marks the head configured: a click that lands
    // while another command is in flight is ignored by design.
    //
    // Two sources of seeds: the fields (a fixture or something the operator
    // typed) and the sealed copy in the vault. With the fields empty the page
    // asks head.saved once; if the vault has them, Connect head runs with
    // empty fields and the worker reads them back.
    let savedAsked = false;
    const timer = setInterval(() => {
      const dataset = document.body.dataset;

      if (dataset.headConfigured === "true") {
        clearInterval(timer);

        return;
      }

      if (dataset.bootComplete !== "true" || dataset.vaultOpen !== "true" ||
          dataset.identitySet !== "true") return;

      const relays = document.getElementById("relays");

      if (!relays || !relays.value.trim()) return;
      if (!globalThis.__tinylink_ui) return;

      const phrase = document.getElementById("head-btc-phrase");
      const filled = !!(phrase && phrase.value.trim());

      if (!filled && !savedAsked) {
        savedAsked = true;
        globalThis.__tinylink_ui("head-saved");

        return;
      }

      if (!filled && dataset.headSaved !== "true") return;

      globalThis.__tinylink_ui("head-configure");
    }, 500);
  }

  if (new URLSearchParams(location.search).get("vaulttest") === "1") {
    const timer = setInterval(() => {
      if (document.body.dataset.bootComplete !== "true") return;
      clearInterval(timer);
      const button = document.querySelector("[data-uicmd='vault-selftest']");
      if (button) button.click();
    }, 50);
  }

  if (autoping > 0) {
    const timer = setInterval(() => {
      if (document.body.dataset.bootComplete !== "true") return;
      clearInterval(timer);
      const button = document.getElementById("ping");
      for (let i = 0; i < autoping; i += 1) button.click();
    }, 50);
  }

  /*
   * --------------------------------------------------------- boot watcher ---
   *
   * Two document flags, both set by the page domain when it sees the
   * corresponding protocol message:
   *
   *   data-worker-ready    the worker's loop is running
   *   data-hello-verified  the greeting came back and rendered
   *
   * The second implies the first, the link, and both wasm modules.
   */
  let deadline = null;

  const watch = setInterval(() => {
    const dataset = document.body.dataset;

    if (dataset.workerReady === "true") {
      boot.set("worker", "done");
      boot.say("worker module running");
    }

    if (deliver) {
      boot.set("link", "done");
    }

    if (dataset.helloVerified === "true") {
      clearInterval(watch);

      if (deadline !== null) clearTimeout(deadline);

      boot.set("link", "done");
      boot.set("page", "done");
      boot.set("worker", "done");
      boot.complete();

      startAutoRefresh();
    }
  }, 50);

  /*
   * The deadline is a guard, not a completion path: if the greeting never
   * arrives, the overlay must say so instead of spinning forever.
   */
  deadline = setTimeout(() => {
    if (document.body.dataset.bootComplete === "true") return;
    boot.fail("the worker did not answer within 20 seconds");
  }, 20000);

  /*
   * The chain service runs in the worker (a sync loop in the head); the page's
   * side is to re-read what it changed. Without this, a swap that completed on
   * the other head still says "next: sync settlement" until Refresh is pressed,
   * and the wallet cards keep the balance from before the last funding.
   *
   * It is one command at a time and skips while busy, so it can never race an
   * action the operator started. ?autorefresh=0 turns it off.
   */
  let autoRefreshTimer = null;

  const startAutoRefresh = () => {
    if (autoRefreshTimer !== null) return;
    if (new URLSearchParams(location.search).get("autorefresh") === "0") return;

    /*
     * A background read is only worth making when there is a chain to read. A head
     * that has not connected its gateways answers these with a failure every time,
     * so the refresh produced a command, a refusal and a veil flash every twenty
     * seconds on a page that had nothing to sync. The state decides, not the tick:
     * a configured head with its wallet cards filled, or a connected node.
     */
    /*
     * The timer sends the read the visible pane actually uses, and nothing else.
     *
     * A read is now reported in the bottom bar and never takes the veil, so the cost of
     * one is a round trip rather than a blocked page. What it must not do is send a read
     * for a pane that is not open: the engine reads fail on a deployment with no node, and
     * the market reads are irrelevant while looking at the setup card.
     */
    const refreshFor = (dataset) => {
      if (dataset.busy === "true" || dataset.vaultOpen !== "true") return null;
      if (dataset.headConfigured !== "true") return null;
      if (dataset.walletsLoaded !== "true") return null;

      if (dataset.view === "swap" || dataset.view === "swaps") {
        return dataset.selectedSwap ? "swap-refresh" : "engine-dashboard";
      }

      if (dataset.view === "market") return "market-list";

      // Setup, settings, activity, coordination and diagnostics all show the same two
      // wallet cards, which is the read that can change without anyone pressing anything.
      return "wallets-status";
    };

    autoRefreshTimer = setInterval(() => {
      if (!globalThis.__tinylink_ui) return;

      const command = refreshFor(document.body.dataset);

      if (command) globalThis.__tinylink_ui(command);
    }, 20000);
  };

  /*
   * --------------------------------------------------------------- page ---
   */
  boot.set("page", "active");
  boot.say("loading the page module…");

  const go = new Go();

  WebAssembly.instantiateStreaming(fetch("page.wasm"), go.importObject)
    .then(({ instance }) => {
      // Deliberately not awaited: the page's main() runs for the life of
      // the document, and the hooks above are already in place.
      go.run(instance);
    })
    .catch((err) => {
      status("page-status", "wasm failed to load", "state-bad");
      boot.fail("the page module failed to load: " + err);
      console.error("page: page.wasm failed to load:", err);
    });

  /*
   * Go installs __tinylink_deliver from main(). Poll for it, then replay
   * anything that arrived early. This is installed before the Go program
   * starts: go.run() does not return while main() is alive, so a poll placed
   * after it would never run.
   */
setInterval(() => {
    if (!deliver && globalThis.__tinylink_deliver) {
      deliver = globalThis.__tinylink_deliver;
      trace("deliver hook connected, pending=" + pending.length);
      drain();
      boot.set("link", "done");
      boot.say("channel link connected");
    }
  }, 10);
})();
