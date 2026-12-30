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
// (1-minute load) alongside runtime.NumCPU().
func ReadHostPressure() HostPressure {
	return ReadHostPressureFrom(defaultCPUPSIPath, defaultLoadAvgPath, runtime.NumCPU())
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
