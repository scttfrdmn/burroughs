# 0200 — a threaded Go program reaches a browser as a wasip1 module in Workers behind a data port, and GOOS=js stays single-threaded

Date: 2026-12-23 · Status: **accepted**, as D3 of the v0.25.0 plan
([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), row
[#1858](https://github.com/scttfrdmn/burroughs/issues/1858)). Scott approved that plan in plan mode on 2026-12-22.
Its D3 row reads *"ADR: the `syscall/js` question, before any `GOOS=js` work"*, and on the browser host his answer was
*"Separate host, outside Burroughs"*.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text changes. §1's second non-goal stands, and nothing in the engine module
  runs in a browser. No public symbol is added, and no stamped ADR is reversed.

## Context

**Every M runs in a Worker, and a Worker has no DOM.** D1's map
([#1856](https://github.com/scttfrdmn/burroughs/issues/1856)) found that T-2 holds in a browser only if no M runs on
the page's main thread, because a wait traps there. D2 ([#1857](https://github.com/scttfrdmn/burroughs/issues/1857))
ran the fork's threaded `wasip1` guest, threads012, in that shape. It ran under a separate host, gothreads-browser, in
Node and in headless Chrome. Every run gave stock Go's stdout, with 4 agents executing guest code at once, and 1
under the host's neuter.

**`syscall/js` is synchronous and tied to one realm.**
- A `js.Value` is a reference into one JS realm, and a Worker is its own realm.
- JS calls a `js.FuncOf` callback synchronously, and the callback's result is returned to that caller. Stock
  `GOOS=js` can do this because its one M returns to the event loop when its goroutines block, and JS resumes it for
  each callback.

**The consumer that motivated the question puts only data across.** go-notebook's browser build is `GOOS=js`, and
its `syscall/js` use is confined to its transport, `engine/wasm` (read at go-notebook's
`9dfce1fe8663532a2f8827c889f6bb41515b233c`).
- The whole surface is one object, `globalThis.notebook`, with `meta`, `provenance`, `set`, `setMany`, `subscribe`,
  `subscribeValues`, `values` and `start`.
- Its own doc comment says the port is *"plain data both directions; JS never sees a Go type"*.

## Options

**A. A threaded `GOOS=js`, with every `syscall/js` call proxied to the page's main thread.**
- **Each call is a round trip** through the main thread's event loop, with the calling M in `Atomics.wait`. The main
  thread cannot wait, so it answers from a message handler or `Atomics.waitAsync`.
- **A callback loses its synchronous result.** A `js.FuncOf` callback is called on the main thread, which cannot run
  Go (T-2), so it is posted to an M, and its result cannot be returned to its caller. `preventDefault`, a getter's
  value and every synchronous return are lost. That changes `syscall/js`'s semantics rather than porting them.
- **A `js.Value` becomes an index** into a main-thread table, released by finalizers that run on any M.
- **Its cost is fork work:** the fork's `syscall/js` and its `wasm_exec.js` are rewritten.

**B. A threaded `GOOS=js` in which one Worker owns a JS realm.** One designated M holds the realm and returns to its
event loop when its goroutines block, as stock `GOOS=js`'s single M does.
- **That M is js's m0 carve-out.** The census's T-2 row rules it out for the threaded profile: *"every M, the first
  included, sleeps in memory.atomic.wait32, and js's m0 carve-out is ruled out"*. The contract's T-2 provenance names
  that carve-out's scar tissue as the class Burroughs deletes.
- **It still has no DOM.** A Worker's realm offers `fetch`, `OffscreenCanvas` and IndexedDB, but not the DOM, so the
  page still needs a port.
- **The other Ms still proxy.** Every `syscall/js` call made on another M is proxied to the designated one, as in A.

**C. The threaded browser path is `wasip1` only.**
- The program is a threaded `wasip1` module in Workers, under a host such as gothreads-browser.
- The page reaches it through a data port: bytes over its standard streams, or an import the host defines.
- `GOOS=js` stays stock and single-threaded, for programs that need the DOM in process.

## Choice: C

- **It changes no semantics and needs no carve-out.** `syscall/js`'s semantics are untouched, and no carve-out T-2
  rules out is needed. D2 has run its shape.
- **The motivating consumer already has the port C needs.** go-notebook's transport puts only plain data across. A
  `wasip1` sibling of that transport would carry the same data over a stream, and its `--headless --json` mode is the
  shape C2 already drives. It is that repository's to build, if it wants a threaded browser build.
- **A and B are not refused for good.** The trigger is a consumer that needs synchronous DOM access, or a callback's
  synchronous result, from parallel goroutines, which C cannot serve. A's round-trip cost is measured first when that
  trigger fires.

## Consequences

- **No `GOOS=js` work** is done in the fork or in Burroughs, by this record. Its implementation is that absence, so it
  earns no code here.
- **The next code on track D is the port, in gothreads-browser.** Its preview-1 shim serves `fd_write` on fds 1 and 2
  only, so a stream from the page to the guest needs `fd_read` on fd 0, or a host import. It is built when a consumer
  runs there, which is #1875's trigger, and it is recorded on that issue.
- **go-notebook's session is told of this choice.** Its repository's changes are its own.
