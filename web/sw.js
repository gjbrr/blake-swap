"use strict";

/*
 * The installed app's shell cache.
 *
 * Its job is narrow: keep the page, the loader and the two wasm modules so an
 * installed window opens with no network, and keep the last good copy of them
 * while the server is being rebuilt. It deliberately does not cache or intercept
 * anything that carries a participant's state:
 *
 *   - /rpc/ is the node proxy, not the shell;
 *   - WebSocket traffic never reaches a fetch handler;
 *   - no response is cached for a non-GET request.
 *
 * Every request is network-first. That is the development loop this app actually
 * has: `make wasm` rewrites the modules and a refresh must load them, so a
 * cache-first shell would serve last build's protocol. Offline is the fallback,
 * not the default.
 *
 * The version is bumped when the shell's shape changes. Activation deletes every
 * other cache, so a stale module cannot survive a version bump.
 */
const VERSION = "blake-swap-shell-2";

const SHELL = [
  "/",
  "/index.html",
  "/style.css",
  "/page.js",
  "/worker.js",
  "/wasm_exec.js",
  "/manifest.webmanifest",
  "/icon-192.png",
  "/icon-512.png",
  "/icon-maskable-512.png",
  "/apple-touch-icon.png",
  "/favicon-32.png",
];

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(VERSION)
      .then((cache) => cache.addAll(SHELL))
      .then(() => self.skipWaiting()),
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(keys.filter((key) => key !== VERSION).map((key) => caches.delete(key))),
      )
      .then(() => self.clients.claim()),
  );
});

//
// The two wasm modules are the one thing this worker must not touch. They are
// build artifacts, they are fetched with instantiateStreaming, and a response
// whose body this worker has taken over is aborted mid-stream the moment the
// worker is torn down for an update - which is exactly what a deploy does. The
// browser fetching them directly is both correct and the only path that can
// finish.
const isModule = (url) => url.pathname === "/page.wasm" || url.pathname === "/worker.wasm";

const isShellRequest = (url) => {
  if (url.origin !== self.location.origin) return false;
  if (url.pathname.startsWith("/rpc/")) return false;
  if (isModule(url)) return false;

  return true;
};

self.addEventListener("fetch", (event) => {
  const request = event.request;

  if (request.method !== "GET") return;

  const url = new URL(request.url);

  //
  // A module request is passed through untouched. Returning without calling
  // respondWith leaves the browser's own fetch in charge, so a 3 MB body
  // streams, completes, and cannot be aborted by this worker going away.
  //
  if (!isShellRequest(url)) return;

  event.respondWith(
    fetch(request)
      .then((response) => {
        // Only a complete, same-origin success is worth keeping. An opaque or
        // partial response in the shell cache is what turns a transient server
        // error into a permanently broken install.
        if (response.ok && response.type === "basic") {
          const copy = response.clone();

          caches
            .open(VERSION)
            .then((cache) => cache.put(request, copy))
            .catch(() => {
              /* a full quota is not a reason to fail the request */
            });
        }

        return response;
      })
      .catch(async () => {
        const hit = await caches.match(request);

        if (hit) return hit;

        // A navigation with nothing cached for that exact URL still gets the app
        // shell: the page is one document, and the alternative is an offline
        // error page for a route the app handles itself.
        if (request.mode === "navigate") {
          const shell = await caches.match("/index.html");

          if (shell) return shell;
        }

        return Response.error();
      }),
  );
});
