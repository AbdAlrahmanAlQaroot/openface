//go:build linux

package hwfit

import (
	"bufio"
	"math"
	"os"
	"strconv"
	"strings"
)

// DetectSystemMemoryGB detects total physical RAM in GB on Linux by parsing /proc/meminfo.
func DetectSystemMemoryGB() int {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || kb == 0 {
			return 0
		}
		if kb > math.MaxUint64/1024 {
			return bytesToRoundedGB(math.MaxUint64)
		}
		return bytesToRoundedGB(kb * 1024)
	}
	return 0
}
