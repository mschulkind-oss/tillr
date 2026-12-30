package aimd

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
)

const (
	defaultCPUPSIPath      = "/proc/pressure/cpu"
	defaultIOPSIPath       = "/proc/pressure/io"
	defaultCgroupIOPSIPath = "/sys/fs/cgroup/io.pressure"
	defaultMemPSIPath      = "/proc/pressure/memory"
	defaultLoadAvgPath     = "/proc/loadavg"
	defaultOnlineCPUPath   = "/sys/devices/system/cpu/online"
	defaultCPUInfoPath     = "/proc/cpuinfo"
)

// PSIReadings holds the Linux Pressure Stall Information some avg60 percentages
// (0..100) for CPU, IO, and memory, plus CPU some avg10.
type PSIReadings struct {
	Available bool
	CPUAvg10  float64
	CPUAvg60  float64
	IOAvg60   float64
	MemAvg60  float64
}

// HostPressure holds local host CPU pressure (PSI some avg10) and 1-minute
// load average alongside logical CPU count for dispatch throttling.
type HostPressure struct {
	CPUAvg10          float64
	CPUAvg10Available bool
	LoadAvg1          float64
	LoadAvgAvailable  bool
	NumCPU            int
}

// ReadHostPSI reads CPU, IO, and memory some avg60 percentages from
// /proc/pressure/{cpu,io,memory}, preferring container-scoped
// /sys/fs/cgroup/io.pressure for IO when readable and parseable so unrelated
// host block traffic does not falsely throttle an isolated container.
// Unreadable or unparseable files gracefully fall back to zero.
func ReadHostPSI() PSIReadings {
	cpu, cpuAvailable := readPSIFile(defaultCPUPSIPath)
	cpuAvg10, _ := readPSIAvg10File(defaultCPUPSIPath)
	io, ioAvailable := readPSIFileWithFallbackAvailable(defaultCgroupIOPSIPath, defaultIOPSIPath)
	mem, memAvailable := readPSIFile(defaultMemPSIPath)
	return PSIReadings{
		Available: cpuAvailable && ioAvailable && memAvailable,
		CPUAvg10:  cpuAvg10,
		CPUAvg60:  cpu,
		IOAvg60:   io,
		MemAvg60:  mem,
	}
}

// ReadHostPressure reads /proc/pressure/cpu (some avg10) and /proc/loadavg
// (1-minute load) alongside the host CPU count.
func ReadHostPressure() HostPressure {
	return ReadHostPressureFrom(defaultCPUPSIPath, defaultLoadAvgPath, ReadHostCPUCount())
}

// ReadHostCPUCount returns the host's online CPU count from sysfs or
// /proc/cpuinfo so container cgroup quotas (runtime.NumCPU) do not undercount
// host cores when comparing against host-wide /proc/loadavg.
func ReadHostCPUCount() int {
	return readHostCPUCountFrom(defaultOnlineCPUPath, defaultCPUInfoPath, runtime.NumCPU())
}

func readHostCPUCountFrom(onlinePath, cpuinfoPath string, fallback int) int {
	if onlinePath != "" {
		if raw, err := os.ReadFile(onlinePath); err == nil {
			if n, ok := ParseCPUList(string(raw)); ok && n > 0 {
				return n
			}
		}
	}
	if cpuinfoPath != "" {
		if raw, err := os.ReadFile(cpuinfoPath); err == nil {
			if n := countCPUInfoProcessors(string(raw)); n > 0 {
				return n
			}
		}
	}
	return fallback
}

// ParseCPUList parses a Linux CPU range list such as "0-11" or "0-3,8-11".
func ParseCPUList(content string) (int, bool) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return 0, false
	}
	total := 0
	for _, part := range strings.Split(trimmed, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return 0, false
		}
		if loStr, hiStr, ok := strings.Cut(part, "-"); ok {
			lo, err1 := strconv.Atoi(strings.TrimSpace(loStr))
			hi, err2 := strconv.Atoi(strings.TrimSpace(hiStr))
			if err1 != nil || err2 != nil || lo < 0 || hi < lo {
				return 0, false
			}
			total += hi - lo + 1
			continue
		}
		id, err := strconv.Atoi(part)
		if err != nil || id < 0 {
			return 0, false
		}
		total++
	}
	if total <= 0 {
		return 0, false
	}
	return total, true
}

func countCPUInfoProcessors(content string) int {
	count := 0
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "processor"); ok {
			if rest != "" && (rest[0] == ':' || rest[0] == ' ' || rest[0] == '\t') {
				count++
			}
		}
	}
	return count
}

// ReadHostPressureFrom reads CPU PSI some avg10 and 1-minute loadavg from the
// given paths with the supplied logical CPU count.
func ReadHostPressureFrom(cpuPSIPath, loadAvgPath string, numCPU int) HostPressure {
	cpuAvg10, cpuOK := readPSIAvg10File(cpuPSIPath)
	loadAvg1, loadOK := ReadLoadAvgFrom(loadAvgPath)
	return HostPressure{
		CPUAvg10:          cpuAvg10,
		CPUAvg10Available: cpuOK,
		LoadAvg1:          loadAvg1,
		LoadAvgAvailable:  loadOK,
		NumCPU:            numCPU,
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
	cpuAvg10, _ := readPSIAvg10File(cpuPath)
	io, ioAvailable := readPSIFile(ioPath)
	mem, memAvailable := readPSIFile(memPath)
	return PSIReadings{
		Available: cpuAvailable && ioAvailable && memAvailable,
		CPUAvg10:  cpuAvg10,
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
	return readPSIFieldFile(path, ParsePSISomeAvg60)
}

func readPSIAvg10File(path string) (float64, bool) {
	return readPSIFieldFile(path, ParsePSISomeAvg10)
}

func readPSIFieldFile(path string, parse func(string) (float64, bool)) (float64, bool) {
	if path == "" {
		return 0, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, ok := parse(string(raw))
	if !ok {
		return 0, false
	}
	return v, true
}

// ParsePSISomeAvg10 parses a Linux /proc/pressure/{cpu,io,memory} document and
// returns the `avg10` value from the `some` line.
func ParsePSISomeAvg10(content string) (float64, bool) {
	return parsePSISomeField(content, "avg10=")
}

// ParsePSISomeAvg60 parses a Linux /proc/pressure/{cpu,io,memory} document and
// returns the `avg60` value from the `some` line.
func ParsePSISomeAvg60(content string) (float64, bool) {
	return parsePSISomeField(content, "avg60=")
}

func parsePSISomeField(content, prefix string) (float64, bool) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "some" {
			continue
		}
		for _, field := range fields[1:] {
			valStr, ok := strings.CutPrefix(field, prefix)
			if !ok {
				continue
			}
			v, err := strconv.ParseFloat(valStr, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return 0, false
			}
			return v, true
		}
	}
	return 0, false
}

// ReadHostLoadAvg reads the 1-minute load average from /proc/loadavg.
func ReadHostLoadAvg() (float64, bool) {
	return ReadLoadAvgFrom(defaultLoadAvgPath)
}

// ReadLoadAvgFrom reads the 1-minute load average from path.
func ReadLoadAvgFrom(path string) (float64, bool) {
	if path == "" {
		return 0, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	return ParseLoadAvg1(string(raw))
}

// ParseLoadAvg1 parses a Linux /proc/loadavg line and returns the 1-minute load average.
func ParseLoadAvg1(content string) (float64, bool) {
	fields := strings.Fields(content)
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}
