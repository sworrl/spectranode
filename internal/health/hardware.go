package health

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Board says what the node runs on, so the console can show the right
// picture: a Raspberry Pi's device-tree model string, or the DMI vendor and
// product on a PC or VM ("QEMU Standard PC (Q35 + ICH9, 2009)").
type Board struct {
	Model    string `json:"model,omitempty"`    // device tree or DMI product name
	Vendor   string `json:"vendor,omitempty"`   // DMI sys_vendor
	Revision string `json:"revision,omitempty"` // Pi revision code from /proc/cpuinfo
	Virt     string `json:"virt,omitempty"`     // "kvm" etc. when the CPU says it is a guest
	CPU      string `json:"cpu,omitempty"`      // model name
}

// USBInfo is one USB device (not hubs or root hubs), with the descriptor
// strings the console matches against its hardware catalogue.
type USBInfo struct {
	Path         string `json:"path"` // sysfs name, e.g. 4-2 or 1-1.3
	Vendor       string `json:"vendor_id"`
	Product      string `json:"product_id"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Name         string `json:"name,omitempty"` // product string
	Serial       string `json:"serial,omitempty"`
	BCD          string `json:"bcd,omitempty"`   // bcdDevice
	Speed        string `json:"speed,omitempty"` // Mbit/s
	MaxPower     string `json:"max_power,omitempty"`
	Driver       string `json:"driver,omitempty"` // first interface's driver
}

// BTAdapter is a Bluetooth controller from /sys/class/bluetooth, plus the
// bt_cleanroom shim's status when that module is loaded.
type BTAdapter struct {
	Name    string            `json:"name"`          // hci0
	USBPath string            `json:"usb,omitempty"` // sysfs USB device it hangs off
	Address string            `json:"address,omitempty"`
	Status  map[string]string `json:"status,omitempty"`
}

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(b), "\x00\n"))
}

func board() *Board {
	b := &Board{}
	// /proc/device-tree is a link into /sys/firmware, which Docker masks;
	// the node-agent mounts the host's /sys, so read it there.
	for _, p := range []string{"/sys/firmware/devicetree/base/model", "/proc/device-tree/model"} {
		if m := readTrim(p); m != "" {
			b.Model = m
			break
		}
	}
	if b.Model == "" {
		b.Model = readTrim("/sys/class/dmi/id/product_name")
		b.Vendor = readTrim("/sys/class/dmi/id/sys_vendor")
	}
	if f, err := os.Open("/proc/cpuinfo"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), ":")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case k == "Revision" && b.Revision == "":
				b.Revision = v
			case k == "model name" && b.CPU == "":
				b.CPU = v
			case k == "Model" && b.Model == "":
				b.Model = v
			case k == "flags" && strings.Contains(" "+v+" ", " hypervisor "):
				b.Virt = "vm"
			}
		}
		f.Close()
	}
	if b.Virt != "" && strings.Contains(strings.ToLower(b.Vendor+" "+b.Model), "qemu") {
		b.Virt = "kvm"
	}
	if b.Model == "" && b.CPU == "" {
		return nil
	}
	return b
}

func usbAll() []USBInfo {
	devs, _ := filepath.Glob("/sys/bus/usb/devices/*")
	out := []USBInfo{}
	for _, d := range devs {
		name := filepath.Base(d)
		if strings.Contains(name, ":") { // an interface, not a device
			continue
		}
		rd := func(n string) string { return readTrim(filepath.Join(d, n)) }
		v, p := rd("idVendor"), rd("idProduct")
		if v == "" || rd("bDeviceClass") == "09" { // hubs, root hubs
			continue
		}
		u := USBInfo{Path: name, Vendor: v, Product: p, Manufacturer: rd("manufacturer"), Name: rd("product"),
			Serial: rd("serial"), BCD: rd("bcdDevice"), Speed: rd("speed"), MaxPower: rd("bMaxPower")}
		if l, err := os.Readlink(filepath.Join(d, name+":1.0", "driver")); err == nil {
			u.Driver = filepath.Base(l)
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func bluetooth() []BTAdapter {
	hs, _ := filepath.Glob("/sys/class/bluetooth/hci*")
	var out []BTAdapter
	for _, hp := range hs {
		name := filepath.Base(hp)
		if strings.Contains(name, ":") { // hci0:12 connection entries
			continue
		}
		a := BTAdapter{Name: name}
		if real, err := filepath.EvalSymlinks(filepath.Join(hp, "device")); err == nil {
			// .../usb4/4-3/4-3:1.0 -> 4-3
			a.USBPath = strings.SplitN(filepath.Base(real), ":", 2)[0]
		}
		out = append(out, a)
	}
	// The user's bt_cleanroom module reports the controller in key=value lines.
	if b, err := os.ReadFile("/sys/kernel/bt_cleanroom/status"); err == nil {
		st := map[string]string{}
		for _, ln := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(ln, "="); ok {
				st[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		ctl := strings.Fields(st["controller"])
		for i := range out {
			if len(ctl) > 0 && ctl[0] == out[i].Name {
				out[i].Status = st
				out[i].Address = strings.ToUpper(st["bdaddr"])
			}
		}
	}
	return out
}
