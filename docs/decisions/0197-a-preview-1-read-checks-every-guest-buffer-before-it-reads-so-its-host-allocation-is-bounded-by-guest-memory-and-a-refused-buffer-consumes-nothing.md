# 0197 — a preview-1 read checks every guest buffer before it reads, so its host allocation is bounded by guest memory and a refused buffer consumes nothing

Date: 2026-12-23 · Status: **accepted**, as A1 of the v0.25.0 plan
([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), grave
[#1498](https://github.com/scttfrdmn/burroughs/issues/1498)). Scott approved that plan in plan mode on 2026-12-22.
Its A1 row reads *"The iovec is checked against guest memory before any host allocation, and every preview-1 call
that sizes a buffer from guest input is swept for the same shape"*, and this records the design that row needed.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text changes, no public symbol is added, and no stamped ADR is reversed.
  [ADR 0157](0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md)'s
  order of what a stdin read takes is unchanged, because a refused buffer returns before the read takes stdin's
  turn.

## Context

#1498: preview 1's `fd_read` sized a host buffer by the guest's iovec length before it checked the iovec against
guest memory. A one-page guest could make the host allocate 4 GiB in one call. The range was checked only by the
write of the bytes that came, so a source longer than what fit was read and then refused, and its bytes were lost.

**The issue named the reference's answer as the first step**, because three outcomes were possible:
1. refuse before the read;
2. cap the read to what fits;
3. read, then refuse.

The answers below were read on 2026-12-23, darwin/arm64, with a WAT guest. It has a one-page memory, an iovec at
1024, and a follow-up 8-byte read to show what was consumed.

| Case | wasmtime 49.0.3 | wazero 1.12.0 | Burroughs before |
|---|---|---|---|
| short source (16 bytes), iovec past memory, length ≤ 64 MiB | reads; errno 0, 16 bytes | `EFAULT`, nothing consumed | reads; errno 0, 16 bytes |
| short source, length ≥ 128 MiB | `ENOMEM` (48), nothing consumed | `EFAULT`, nothing consumed | reads; errno 0, after allocating the length |
| long source (100 000 bytes), iovec past memory by 1 KiB | **traps** (`Pointer out of bounds`) | `EFAULT`, nothing consumed | `EFAULT`, **bytes consumed and lost** |
| `random_get` past memory | traps | `EFAULT` | `EFAULT`, after drawing the length (2^32-1: 3.57 GB peak RSS) |

- **wasmtime's answer depends on how much the source holds:** the same call succeeds on a short source and traps the
  guest on a long one. Its `random_get` checks the whole range first and traps.
- **wazero checks each buffer before it reads,** answering `EFAULT` and consuming nothing.
- **Burroughs before** shared wasmtime's dependence on the source, and allocated whatever length it was given.

## Decision

**A read's answer does not depend on how much its source holds.** So, in preview 1's `fd_read` and `fd_pread`,
every non-empty iovec's buffer and the count's word are checked against guest memory before the call reads a byte
(`readTargets`). A buffer that does not fit is `EFAULT`, and nothing is read. `random_get` checks its buffer before it
draws a byte. The check is `Caller.CheckRange` through `mCheck`.
- **The host allocation is bounded by the guest's own memory.** A length is used only after its range is checked.
- **A refused buffer consumes nothing.** A long source keeps its bytes for the next read.
- **Every buffer is checked, not only the ones the read reaches.** wazero checks each iovec as it reaches it, so a
  later bad iovec is refused after an earlier one has consumed bytes. Checking all of them first keeps the answer
  independent of the source here too.
- **`EFAULT`, not a trap,** because it is every other preview-1 accessor's answer to a guest pointer it refuses
  (`mRead`'s comment). A bad pointer is the guest's error to hear about, and wazero agrees.

**Where this differs from wasmtime:** on a short source with a buffer past memory, wasmtime reads and Burroughs answers
`EFAULT`. That is the one case where wasmtime's answer is not a trap or a refusal, and it is the case that made its
answer depend on the source. A guest relying on it already traps under wasmtime as soon as its source holds more.

**Options not taken:**
- **Cap the read to what fits** (option 2). The call would always succeed, but a buffer the guest got wrong would
  read as a short read, hiding its bug. No reference engine does this.
- **Cap every read at a fixed size,** to bound the allocation below the guest's memory. A short read is legal, but a
  regular file's read returns less than asked only at its end, and programs rely on that. The allocation is bounded
  by the guest's own footprint, which is what #1498 asked for.
  **Trigger:** a host that must bound a guest's reads below its memory.

## The sweep

Every preview-1 function that sizes a host buffer from a guest length, read on main at
[36a2f334](https://github.com/scttfrdmn/burroughs/commit/36a2f334):
- `fd_read` (`readSome`, and `readStream.read` for stdin and streams): **repaired**.
- `fd_pread` (`make([]byte, n)`): **repaired**.
- `random_get` (`randomBytes(n)`): **repaired**.
- `fd_write` and `fd_pwrite`: already safe. They read the buffer through `mRead`, which checks the range before it copies.
- `fd_readdir`: already safe. Its writes are bounded by `buf_len` and its allocations are fixed-size headers.
- `path_readlink` and `sock_recv`: not implemented. Each answers `ENOSYS`.
- The component host's `get-random-bytes`, `blocking-read` and producer reads: **already capped**
  (`randomBytesCap`, `blockingRead`'s cap and `producerReadCap`), so they are not this shape.

## Consequences

- `TestAReadsBuffersAreCheckedBeforeItReads` witnesses each repaired call. Its rows are:
  - six refused rows: fd_read at 256 MiB, at 2^32-1, with a later bad iovec and with a bad count; fd_pread; and
    random_get;
  - three control rows.

  Each refused row must answer `EFAULT`, write no count, and leave stdin unread, with the run's host allocation
  under 64 MiB. Under its neuter (`mCheck` admitting every range), all six refused rows fail.
- #1498 shuts with the merge.
