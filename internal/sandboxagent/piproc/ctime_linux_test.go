//go:build linux

package piproc

import "syscall"

func changeTime(st *syscall.Stat_t) syscall.Timespec { return st.Ctim }
