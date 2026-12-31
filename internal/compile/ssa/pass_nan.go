// Copyright 2026 Scott Friedman. Licensed under the Apache License, Version 2.0.

//go:build burroughs_compiler

package ssa

// passNaNCanonElisionOpt removes a NaN canonicalisation whose value no instruction can observe the payload of
// (ADR 0205, Amendment 2). The frontend canonicalises the result r of every arithmetic float instruction, on a
// backend with no default-NaN mode, as s = select(fcmp ne r r, k, r). Here a canonicalisation is any select of
// that shape whose k is a constant: when r is a NaN, s is k whatever r's payload, so the shape erases the
// payload whoever wrote it.
//
// s is elided, and its uses take r, when every use of s is one of these:
//   - an instruction whose result does not depend on a NaN operand's payload or sign: a float compare, or a
//     conversion to an integer, which traps or saturates on any NaN;
//   - an arithmetic float instruction that gives a NaN whenever an operand is a NaN, and whose own result is
//     canonicalised by the same shape. Its result is then the same NaN, k, on both tiers, kept or elided by
//     this rule in its turn.
//
// Any other use observes the bits: a store, a call or return, a block argument, a select, a reinterpretation,
// abs, neg and copysign, whose operands' sign bits reach their results. A block argument is not followed, so
// a canonicalisation feeding a loop's carried value is kept. Induction on the uses shows every value that an
// observing use reads is either a kept canonicalisation's or one this pass never touched, so the tiers agree
// on every bit observed.
func passNaNCanonElisionOpt(b *builder) {
	canon := map[ValueID][2]Value{}     // s's ID -> {s, r}
	canonicalised := map[ValueID]bool{} // r, for every canonicalisation's r
	for blk := b.blockIteratorBegin(); blk != nil; blk = b.blockIteratorNext() {
		for cur := blk.rootInstr; cur != nil; cur = cur.next {
			if cur.Opcode() != OpcodeSelect {
				continue
			}
			c, k, r := cur.SelectData()
			c, k, r = b.resolveAlias(c), b.resolveAlias(k), b.resolveAlias(r)
			cmp, kdef := b.InstructionOfValue(c), b.InstructionOfValue(k)
			if cmp == nil || kdef == nil || cmp.Opcode() != OpcodeFcmp || !kdef.Constant() {
				continue
			}
			x, y, cond := cmp.FcmpData()
			if cond != FloatCmpCondNotEqual || b.resolveAlias(x) != r || b.resolveAlias(y) != r {
				continue
			}
			canon[cur.Return().ID()] = [2]Value{cur.Return(), r}
			canonicalised[r.ID()] = true
		}
	}
	if len(canon) == 0 {
		return
	}
	observed := map[ValueID]bool{}
	use := func(user *Instruction, v Value) {
		if !v.Valid() {
			return
		}
		v = b.resolveAlias(v)
		if _, ok := canon[v.ID()]; !ok {
			return
		}
		switch user.Opcode() {
		case OpcodeFcmp, OpcodeFcvtToSint, OpcodeFcvtToUint, OpcodeFcvtToSintSat, OpcodeFcvtToUintSat:
			return
		case OpcodeFadd, OpcodeFsub, OpcodeFmul, OpcodeFdiv, OpcodeFmin, OpcodeFmax, OpcodeSqrt, OpcodeCeil,
			OpcodeFloor, OpcodeTrunc, OpcodeNearest, OpcodeFdemote, OpcodeFpromote:
			if canonicalised[user.Return().ID()] {
				return
			}
		}
		observed[v.ID()] = true
	}
	for blk := b.blockIteratorBegin(); blk != nil; blk = b.blockIteratorNext() {
		for cur := blk.rootInstr; cur != nil; cur = cur.next {
			v1, v2, v3, vs := cur.Args()
			use(cur, v1)
			use(cur, v2)
			use(cur, v3)
			for _, v := range vs {
				use(cur, v)
			}
		}
	}
	for id, sr := range canon {
		if !observed[id] {
			b.alias(sr[0], sr[1])
		}
	}
}
