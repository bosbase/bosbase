package core

import (
	"bufio"
	"log/slog"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	// lowMemoryThreshold is the memory size up to which the defaults are tuned for small machines.
	lowMemoryThreshold int64 = 1 << 30

	// memoryLimitEnv sets the memory budget of BosBase in MB (overrides the detected limit).
	memoryLimitEnv = "BOSBASE_MEMORY_LIMIT_MB"
)

// MemoryLimitBytes returns the memory available to the process: the container (cgroup)
// limit or the total RAM of the machine, whichever is lower.
// It returns 0 when it can't be detected.
func MemoryLimitBytes() int64 {
	if mb, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(memoryLimitEnv)), 10, 64); err == nil && mb > 0 {
		return mb << 20
	}

	var limit int64
	consider := func(v int64) {
		if v > 0 && (limit == 0 || v < limit) {
			limit = v
		}
	}

	// cgroup v2, then v1 ("max" or a huge number means unlimited)
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && v < 1<<50 {
			consider(v)
		}
	}

	if f, err := os.Open("/proc/meminfo"); err == nil {
		defer f.Close()
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 2 && fields[0] == "MemTotal:" {
				if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					consider(kb << 10)
				}
				break
			}
		}
	}

	return limit
}

// IsLowMemory reports whether the machine (or the container) has 1GB of memory or less.
func IsLowMemory() bool {
	limit := MemoryLimitBytes()
	return limit > 0 && limit <= lowMemoryThreshold
}

// ApplyMemoryTuning keeps the Go heap inside the memory available to the process:
// it sets a soft memory limit (75% of the detected limit, so the garbage collector works
// harder instead of the process being killed by the OOM killer) unless GOMEMLIMIT is set,
// and a lower GC percent on small machines unless GOGC is set.
func ApplyMemoryTuning(logger *slog.Logger) {
	limit := MemoryLimitBytes()
	if limit <= 0 {
		return
	}

	if os.Getenv("GOMEMLIMIT") == "" {
		target := max(limit/100*75, 48<<20)
		debug.SetMemoryLimit(target)
		if logger != nil {
			logger.Info("Memory limit applied", "available", limit>>20, "goMemLimitMB", target>>20)
		}
	}
	if os.Getenv("GOGC") == "" && limit <= lowMemoryThreshold {
		debug.SetGCPercent(50)
	}
}
