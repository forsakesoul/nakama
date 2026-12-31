package herdr

import "sync/atomic"

var calls atomic.Int64

// Calls 是本进程实际起过的宿主子进程次数；缓存命中不算。
func Calls() int64 { return calls.Load() }
