package proc

func lookup(pid int) (Proc, error) { return readProcfs("/proc", pid) }
