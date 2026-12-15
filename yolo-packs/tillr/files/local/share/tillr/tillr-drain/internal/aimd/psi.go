package aimd

import (
	"os"
	"strconv"
	"strings"
)

const (
	defaultCPUPSIPath      = "/proc/pressure/cpu"
	defaultIOPSIPath       = "/proc/pressure/io"
	defaultCgroupIOPSIPath = "/sys/fs/cgroup/io.pressure"
	defaultMemPSIPath      = "/proc/pressure/memory"
)

// PSIReadings holds the Linux Pressure Stall Information some avg60 percentages
// (0..100) for CPU, IO, and memory.
type PSIReadings struct {
	Available bool
	CPUAvg60  float64
	IOAvg60   float64
	MemAvg60  float64
}

// ReadHostPSI reads CPU, IO, and memory some avg60 percentages from
// /proc/pressure/{cpu,io,memory}, preferring container-scoped
// /sys/fs/cgroup/io.pressure for IO when readable and parseable so unrelated
// host block traffic does not falsely throttle an isolated container.
// Unreadable or unparseable files gracefully fall back to zero.
func ReadHostPSI() PSIReadings {
	cpu, cpuAvailable := readPSIFile(defaultCPUPSIPath)
	io, ioAvailable := readPSIFileWithFallbackAvailable(defaultCgroupIOPSIPath, defaultIOPSIPath)
	mem, memAvailable := readPSIFile(defaultMemPSIPath)
	return PSIReadings{
		Available: cpuAvailable && ioAvailable && memAvailable,
		CPUAvg60:  cpu,
		IOAvg60:   io,
		MemAvg60:  mem,
	}
}

func readPSIFileWithFallback(primary, fallback string) float64 {
	v, _ := readPSIFileWithFallbackAvailable(primary, fallback)
	return v
}

func readPSIFileWithFallbackAvailable(primary, fallback string) (float64, bool) {
	if primary != "" {
		if raw, err := os.ReadFile(primary); err == nil {
			if v, ok := ParsePSISomeAvg60(string(raw)); ok {
				return v, true
			}
		}
	}
	return readPSIFile(fallback)
}

// ReadPSIFrom reads CPU, IO, and memory some avg60 percentages from the given
// paths, falling back to zero when a file is missing, unreadable, or unparseable.
func ReadPSIFrom(cpuPath, ioPath, memPath string) PSIReadings {
	cpu, cpuAvailable := readPSIFile(cpuPath)
	io, ioAvailable := readPSIFile(ioPath)
	mem, memAvailable := readPSIFile(memPath)
	return PSIReadings{
		Available: cpuAvailable && ioAvailable && memAvailable,
		CPUAvg60:  cpu,
		IOAvg60:   io,
		MemAvg60:  mem,
	}
}

// ReadPSIFile reads a Linux PSI file and returns its `some avg60` percentage,
// or 0 if the file cannot be read or parsed.
func ReadPSIFile(path string) float64 {
	v, _ := readPSIFile(path)
	return v
}

func readPSIFile(path string) (float64, bool) {
	if path == "" {
		return 0, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, ok := ParsePSISomeAvg60(string(raw))
	if !ok {
		return 0, false
	}
	return v, true
}

// ParsePSISomeAvg60 parses a Linux /proc/pressure/{cpu,io,memory} document and
// returns the `avg60` value from the `some` line.
func ParsePSISomeAvg60(content string) (float64, bool) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "some" {
			continue
		}
		for _, field := range fields[1:] {
			valStr, ok := strings.CutPrefix(field, "avg60=")
			if !ok {
				continue
			}
			v, err := strconv.ParseFloat(valStr, 64)
			if err != nil || v < 0 {
				return 0, false
			}
			return v, true
		}
	}
	return 0, false
}
