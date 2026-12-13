// Package health samples host vitals that matter for a remote SDR node:
// SoC temperature and Raspberry Pi throttling (a roof pod gets hot), WiFi
// signal, load, memory, disk, and which RTL-SDR dongles are plugged in.
package health

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Report struct {
	Time      time.Time   `json:"time"`
	Hostname  string      `json:"hostname"`
	TempC     *float64    `json:"temp_c,omitempty"`
	Throttled *Throttle   `json:"throttled,omitempty"`
	Load      [3]float64  `json:"load"`
	CPUs      int         `json:"cpus"`
	MemTotalM int         `json:"mem_total_mb"`
	MemAvailM int         `json:"mem_avail_mb"`
	DiskFreeG float64     `json:"disk_free_gb"`
	DiskTotG  float64     `json:"disk_total_gb"`
	UptimeS   int64       `json:"uptime_s"`
	WiFi      []WiFi      `json:"wifi,omitempty"`
	SDRs      []USBDev    `json:"sdrs"`
	Board     *Board      `json:"board,omitempty"`     // hardware.go
	USB       []USBInfo   `json:"usb,omitempty"`       // every USB device but hubs
	Bluetooth []BTAdapter `json:"bluetooth,omitempty"` // controllers
}

// Throttle decodes the Pi firmware's get_throttled bitmask.
type Throttle struct {
	Raw              string `json:"raw"`
	UnderVoltage     bool   `json:"under_voltage"`
	FreqCapped       bool   `json:"freq_capped"`
	Throttled        bool   `json:"throttled"`
	SoftTempLimit    bool   `json:"soft_temp_limit"`
	UnderVoltageEver bool   `json:"under_voltage_ever"`
	ThrottledEver    bool   `json:"throttled_ever"`
}

type WiFi struct {
	Iface     string  `json:"iface"`
	Quality   float64 `json:"quality"` // link quality, /70 on most drivers
	SignalDBm float64 `json:"signal_dbm"`
}

type USBDev struct {
	Path    string `json:"path"`
	Vendor  string `json:"vendor_id"`
	Product string `json:"product_id"`
	Name    string `json:"name,omitempty"`
	Serial  string `json:"serial,omitempty"`
}

// Sample reads everything available; missing sources are simply omitted
// so the same agent runs on a Pi and on an x86 hub.
func Sample(diskPath string) Report {
	r := Report{Time: time.Now().UTC(), CPUs: runtime.NumCPU()}
	r.Hostname, _ = os.Hostname()
	if v, err := readFloat("/sys/class/thermal/thermal_zone0/temp"); err == nil {
		t := v / 1000
		r.TempC = &t
	}
	r.Throttled = throttled()
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		f := strings.Fields(string(b))
		for i := 0; i < 3 && i < len(f); i++ {
			r.Load[i], _ = strconv.ParseFloat(f[i], 64)
		}
	}
	mem := meminfo()
	r.MemTotalM, r.MemAvailM = mem["MemTotal"]/1024, mem["MemAvailable"]/1024
	var st syscall.Statfs_t
	if syscall.Statfs(diskPath, &st) == nil {
		r.DiskFreeG = float64(st.Bavail) * float64(st.Bsize) / 1e9
		r.DiskTotG = float64(st.Blocks) * float64(st.Bsize) / 1e9
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			u, _ := strconv.ParseFloat(f[0], 64)
			r.UptimeS = int64(u)
		}
	}
	r.WiFi = wifi()
	r.SDRs = sdrs()
	r.Board, r.USB, r.Bluetooth = board(), usbAll(), bluetooth()
	return r
}

func readFloat(p string) (float64, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
}

func throttled() *Throttle {
	// Pi 1–4: soc/soc:firmware; Pi 5 names its SoC node by address
	// (soc@107c000000/soc@107c000000:firmware).
	b, err := os.ReadFile("/sys/devices/platform/soc/soc:firmware/get_throttled")
	if err != nil {
		m, _ := filepath.Glob("/sys/devices/platform/soc*/soc*:firmware/get_throttled")
		if len(m) == 0 {
			return nil
		}
		if b, err = os.ReadFile(m[0]); err != nil {
			return nil
		}
	}
	s := strings.TrimSpace(string(b))
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return nil
	}
	return &Throttle{
		Raw:              "0x" + s,
		UnderVoltage:     v&0x1 != 0,
		FreqCapped:       v&0x2 != 0,
		Throttled:        v&0x4 != 0,
		SoftTempLimit:    v&0x8 != 0,
		UnderVoltageEver: v&0x10000 != 0,
		ThrottledEver:    v&0x40000 != 0,
	}
}

func meminfo() map[string]int {
	out := map[string]int{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		if fs := strings.Fields(v); len(fs) > 0 {
			out[k], _ = strconv.Atoi(fs[0])
		}
	}
	return out
}

// wifi parses /proc/net/wireless (needs network_mode: host to see the
// host's interfaces from a container).
func wifi() []WiFi {
	f, err := os.Open("/proc/net/wireless")
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []WiFi
	sc := bufio.NewScanner(f)
	for i := 0; sc.Scan(); i++ {
		if i < 2 {
			continue // headers
		}
		iface, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fs := strings.Fields(rest)
		if len(fs) < 3 {
			continue
		}
		q, _ := strconv.ParseFloat(strings.TrimSuffix(fs[1], "."), 64)
		s, _ := strconv.ParseFloat(strings.TrimSuffix(fs[2], "."), 64)
		out = append(out, WiFi{Iface: strings.TrimSpace(iface), Quality: q, SignalDBm: s})
	}
	return out
}

// Realtek RTL2832U-based SDR USB IDs.
var sdrIDs = map[string]bool{"0bda:2838": true, "0bda:2832": true}

func sdrs() []USBDev {
	devs, _ := filepath.Glob("/sys/bus/usb/devices/*")
	out := []USBDev{}
	for _, d := range devs {
		rd := func(n string) string {
			b, _ := os.ReadFile(filepath.Join(d, n))
			return strings.TrimSpace(string(b))
		}
		v, p := rd("idVendor"), rd("idProduct")
		if !sdrIDs[v+":"+p] {
			continue
		}
		out = append(out, USBDev{Path: filepath.Base(d), Vendor: v, Product: p, Name: rd("product"), Serial: rd("serial")})
	}
	return out
}
