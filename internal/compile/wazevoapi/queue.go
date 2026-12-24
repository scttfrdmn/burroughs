// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/wazevoapi/queue.go: the build constraint and
// the import paths are changed, and it is formatted by gofumpt. Further changes, where there are
// any, are marked in place.

//go:build burroughs_compiler

package wazevoapi

// Queue is the resettable queue where the underlying slice is reused.
type Queue[T any] struct {
	index int
	Data  []T
}

func (q *Queue[T]) Enqueue(v T) {
	q.Data = append(q.Data, v)
}

func (q *Queue[T]) Dequeue() (ret T) {
	ret = q.Data[q.index]
	q.index++
	return ret
}

func (q *Queue[T]) Empty() bool {
	return q.index >= len(q.Data)
}

func (q *Queue[T]) Reset() {
	q.index = 0
	q.Data = q.Data[:0]
}
