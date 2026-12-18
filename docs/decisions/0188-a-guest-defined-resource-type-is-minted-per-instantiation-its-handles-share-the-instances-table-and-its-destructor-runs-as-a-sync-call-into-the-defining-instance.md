# 0188 — A guest-defined resource type is minted per instantiation, its handles share the instance's table, and its destructor runs as a sync call into the defining instance

Date: 2026-12-18 · Status: **accepted**, as B2 of the v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731), [#1251](https://github.com/scttfrdmn/burroughs/issues/1251)). Scott approved that plan in plan mode on 2026-12-17. It requires an ADR before the code of each row that chooses a design, and it names this row's choice: where a destructor runs, and on which instance's agent. The deliberation is [#1754](https://github.com/scttfrdmn/burroughs/issues/1754).

No contract text changes, no public symbol is added, and this record reverses no stamped ADR. It builds what [ADR 0117](0117-a-host-resource-is-an-entry-in-the-holding-instances-own-handle-table-named-by-its-wasi-identity-and-its-drop-is-real.md) put out of scope: `resource.new`, `resource.rep` and a guest type's `resource.drop`.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

#1251 holds 60 rows of the component-model lane: 41 in `linking/unit`, 10 in `resources/handle-table`, 3 in `async/drop-cross-task-borrow`, 2 in `async/dtor-context-is-zero`, 2 in `resources/borrows`, and 1 each in `resources/multiple-resources` and `async/reentrance`.

- **The reference.**
  - `def:ResourceType` is an object compared by identity. It carries the instance that defined it (`impl_inst`), its rep type and an optional destructor.
  - `def:canon_resource_new` checks `may_leave` and adds an own over the guest's rep. `def:canon_resource_rep` reads a handle's rep and checks no `may_leave`.
  - `def:canon_resource_drop` removes the handle, then traps on the wrong type or a lend outstanding. For an own, it lifts the destructor as a sync `[] -> []` into `rt.impl_inst`, lowers it into the dropping instance, and calls it with the rep.
- **The engine.**
  - `resource.new` and `resource.rep` bound the refusing stub. A guest type's drop reached `dropUnnamedFunc`, which traps on a dead index and leaves a live one alone.
  - The walk recorded a type-space entry's host identity only (`typeIdents`). A guest type had none, and a type export was absent from an instance's exports (`exportRef`).
  - `crossOwnType` refused a guest type's own crossing a call.

## Options for where the destructor runs

- (a) **A sync call into the defining instance, through the path a sync lift takes** (`compFunc.invokeSync`). The call carries the dropping Thread's run chain and its agent, as a sync cross-component lower does (`callerChainContext`).
- (b) **A direct core call on the defining instance's core instance.** It is cheaper. But it has no implicit Thread and no run slot, so it races the defining instance's other agents.
- (c) **Queued to the defining instance's agent, after the drop returns.** The reference runs the destructor inside the drop, so this would reorder its effects after the dropper's next instruction.

## Choice

**(a).** It is the reference's `store.lift` then `store.lower`, built from parts this engine has, and every rule that guards a sync cross-component call guards it too. A destructor in the dropping instance re-enters the run slot its caller's chain holds.

### 1. A type is minted once per instantiation

`typeStep` mints a type for each resource definition it walks (`defineGuestResource`). It takes a number from the counter that host types take theirs from, so no two types share one, and records the type in `typeRes`, beside the identity. The destructor's core function is resolved there, because the walk defines index spaces in order. It becomes a `compFunc` carrying the defining instance's tables, Thread table and run slot, as a `canon lift`'s does.

A type travels as the reference's object does:
- an export carries its type (`exportRef`, `typeDef`);
- an alias of a guest instance's type export reads it from the instance's exports;
- a type argument binds a child's type import to it (`compArgRef`).

`hostResourceAt` answers the guest type first, then the host identity.

### 2. The handles share the instance's table

A guest type's handle is an entry in the same `canon.HandleTable` as a host type's, holding the type's number and the guest's rep, with no Go object beside it. `closeAll` destroys a host type's owns only: a guest type's rep can equal a host own's rep, and deleting `objs[rep]` would drop the host object. No guest destructor runs at teardown, since the instance that would run it is closing.

### 3. The three built-ins

- **`resource.new`** checks `may_leave`, then adds an own at the index the free list gives (`guestNewFunc`). It traps when the table is full (`HandleTable.Full`, def:Table.add).
- **`resource.rep`** is bound without the guard, as def:canon_resource_rep checks none (`guestRepFunc`). It traps on an unknown index and on the wrong type.
- **`resource.drop`** traps on an unknown index, the wrong type, and a lend outstanding, in that order (`guestDropFunc`). For an own, the destructor then runs as choice (a), outside the table's lock. A drop of a type the walk resolves to neither kind keeps `dropUnnamedFunc`.

### 4. An own crosses a sync call carrying its rep

`crossOwnType` resolves a guest type through the callee's walk, and `give` moves its own with the rep unchanged (def:lift_own, def:add_own). A host type's own is re-minted under the receiving table's rep, with its object.

### 5. A borrow crossing a sync call is lent for it

A top-level `borrow<R>` parameter of a guest type is lent for the call (`crossLends`):
- the caller's handle is lent (def:lift_borrow), so its drop or its move as an own traps until the callee returns;
- the callee receives the rep itself when it defined R (def:pass_rep_not_handle). Otherwise it receives a borrow handle in its own table (def:add_borrow), counted in the call's scope (`canon.BorrowScope`), and its drop lowers the count;
- when the callee returns, a count above zero traps (def:Task.return_:"trap_if(self.num_borrows > 0)"), and the caller's lends end (def:Subtask.deliver_resolve).

**The return check runs after the callee's post-return**, where the reference's runs before it. A post-return runs with `may_leave` false, so it cannot drop a borrow handle, and the count it leaves is the count it found. The trap locks the instance either way.

A host type's borrow stays refused. Its object is keyed by the caller's rep in the caller's table, and the callee's host methods read the callee's table.

### 6. Kept refused, by name

- **The async arms.** A guest type's own in `task.return`'s result is refused (`ownsInto`), as is any handle on an async lower. `async/drop-cross-task-borrow`'s three rows lend a borrow across an async call, and `async/dtor-context-is-zero`'s two read a destructor's context; each still reaches a binding this engine leaves to the refusing stub. Their 5 rows stay mapped to #1251.
- **An own returned to the embedder.** `resources/handle-table:324` asserts the lift's wrong-type trap, and the export refuses the own before it lifts it.
- **A type in an inline instance's exports** ([#1669](https://github.com/scttfrdmn/burroughs/issues/1669)). `compExportRef` refuses it, as before. Answering it moves `validation/annotated-names:176` from declined to a wrong answer. The suite asserts that component invalid, by a rule this engine's validator does not check.

## Consequences

- **The lane.** 54 of #1251's rows answer: 47 by points 1 to 4, and 7 by point 5. So do three unmapped rows: `values/post-return:346` and `values/post-return:347`, whose post-return reads a rep while its instance may not leave, and `resources/handle-table:293`, which a declined row had blocked. [#1666](https://github.com/scttfrdmn/burroughs/issues/1666)'s one row, `resources/handle-table:213`, answers too: it is a borrow of index 3, which the lend traps on. The 6 rows of point 6 stay mapped to #1251.
- **`canonbuiltins_test.go`'s statuses merge.** ADR 0117 split them, as `resource-drop-host-types` and `resource-refused-at-call`. All three are `resources` again.
- **The witnesses:**
  - `TestADropRunsItsDestructorInTheDefiningInstance` runs `guest-resource.wasm` against wasmtime 49.0.3's committed 37. The lane's destructor rows each drop in another instance than the definer's, and this one drops in the definer, under the run slot its export holds.
  - `TestALentBorrowIsCheckedAtTheCalleesReturn` runs `guest-borrow.wasm` against wasmtime 49.0.3's committed `release: 11` and its trap for `keep`. The lane's borrow rows each lend to the definer, so none adds a borrow handle.
  - `TestCloseAllLeavesAGuestOwnAndClosesTheHostObjectBesideIt` reads point 2's teardown rule.
  - `TestADropOfATypeResolvedToNoneTrapsOnADeadIndex` runs `drop-unresolved.wasm`. It is `dropUnnamedFunc`'s witness, since the lane rows that witnessed it now reach `guestDropFunc`.

## The build, as measured

On darwin/arm64 at go1.26.12:
- **The component-model lane:** 1190 pass, 0 fail, 307 unsupported, 383 blocked and 1 nyi-fail. It read 1132, 364 and 384 before, and the bounds move with it.
- **The WASI 0.3 lane** is unchanged.
- **The packages:** `internal/component`, `internal/spec` and the root package pass.
- **Neuters, each named at its site:**
  - point 3, return before the destructor: `linking/unit:727` reads 0 where the suite asserts 10, with 18 more rows of `linking/unit` and `async/reentrance:198`;
  - choice (a), call the destructor without the dropping Thread's chain: `self-drop()` does not return within 10 s;
  - point 4, re-mint a guest own as a host own: `linking/unit:790` reads 2 where the suite asserts 9;
  - point 2, destroy every own at teardown: the host object is closed 0 times;
  - point 5, skip the return check: `keep()` returns 1 where wasmtime traps;
  - point 5, keep the lends: `release()` traps at the caller's drop, its handle lent twice;
  - point 5, a borrow handle's drop leaves its count: `release()` traps as `keep()` does;
  - point 5, add a borrow handle in the definer too: `resources/borrows:159` traps where the suite asserts 42, with `linking/unit:931` to `linking/unit:934` and `resources/multiple-resources:170`;
  - `dropUnnamedFunc` returning for every index: `drop-unresolved`'s run returns 1.

## Rollback

Revert the slice. `resource.new` and `resource.rep` bind the refusing stub again, a guest type's drop traps on a dead index only, and a borrow crossing a call is refused by name. The 55 mapped rows decline again, and the other three return to unsupported and blocked.
