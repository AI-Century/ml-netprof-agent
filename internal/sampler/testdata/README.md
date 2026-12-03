# Sampler test fixtures

`proc_t0`, `proc_t1` and `proc_t2` are three consecutive `/proc/net/dev`
snapshots. The header and line layout are copied from a real Linux 6.x
`/proc/net/dev`; the `eth0` starting values come from a real capture and the
later values and the `ib0` and `docker0` lines are edited by hand so the
expected deltas are easy to check (eth0 +600 bytes per step; ib0 bursts
between t0 and t1, then idles). Tests point the reader at them with `netio.ProcProvider.SetRoots`.
