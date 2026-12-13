package sdrpool

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// usbdevfsReset is USBDEVFS_RESET, _IO('U', 20).
const usbdevfsReset = 'U'<<8 | 20

// RTL2832U vendor/product pairs librtlsdr knows; the generic dongles are
// all 0bda:2838.
var rtlIDs = map[string]bool{"0bda:2838": true, "0bda:2832": true}

type usbDev struct {
	bus, dev     int
	port         string // sysfs name, e.g. 4-2
	serial       string
	manufacturer string
	product      string
}

// rtlDevices lists RTL dongles from sysfs in bus/device order, which is
// the order librtlsdr enumerates them in on Linux.
func rtlDevices(sysfs string) []usbDev {
	paths, _ := filepath.Glob(filepath.Join(sysfs, "bus/usb/devices/*"))
	var out []usbDev
	for _, p := range paths {
		vid := readTrim(filepath.Join(p, "idVendor"))
		pid := readTrim(filepath.Join(p, "idProduct"))
		if !rtlIDs[vid+":"+pid] {
			continue
		}
		b, _ := strconv.Atoi(readTrim(filepath.Join(p, "busnum")))
		d, _ := strconv.Atoi(readTrim(filepath.Join(p, "devnum")))
		out = append(out, usbDev{bus: b, dev: d, port: filepath.Base(p), serial: readTrim(filepath.Join(p, "serial")),
			manufacturer: readTrim(filepath.Join(p, "manufacturer")), product: readTrim(filepath.Join(p, "product"))})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].bus != out[j].bus {
			return out[i].bus < out[j].bus
		}
		return out[i].dev < out[j].dev
	})
	return out
}

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// ResetUSB issues a USB port reset to a dongle that has stopped streaming
// (rtl_tcp connects but no samples arrive, which a wedged RTL2832U does
// after some sessions). It is the same as unplugging and replugging it.
// The dongle is matched by serial when that is unique, else by index.
func ResetUSB(d Device) error {
	devs := rtlDevices("/sys")
	var pick *usbDev
	n := 0
	for i := range devs {
		if d.Serial != "" && devs[i].serial == d.Serial {
			pick = &devs[i]
			n++
		}
	}
	if n != 1 {
		pick = nil
		if d.Index >= 0 && d.Index < len(devs) {
			pick = &devs[d.Index]
		}
	}
	if pick == nil {
		return fmt.Errorf("dongle %s not found in sysfs", d.ID)
	}
	path := fmt.Sprintf("/dev/bus/usb/%03d/%03d", pick.bus, pick.dev)
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), usbdevfsReset, 0); e != 0 {
		return fmt.Errorf("reset %s: %w", path, e)
	}
	return nil
}

// EnumerateSysfs lists RTL dongles from sysfs without opening any of them,
// so it is safe while a dongle is in use (rtl_test -t opens device 0). The
// order is librtlsdr's index order.
func EnumerateSysfs() ([]Device, error) {
	devs := rtlDevices("/sys")
	if len(devs) == 0 {
		return nil, fmt.Errorf("no RTL-SDR in sysfs")
	}
	out := make([]Device, len(devs))
	for i, u := range devs {
		d := Device{Index: i, Serial: u.serial, Name: strings.TrimSpace(u.manufacturer + " " + u.product)}
		d.ID = d.Serial
		if !hasLetter(d.Serial) {
			d.ID = strconv.Itoa(i)
		}
		out[i] = d
	}
	return out, nil
}

// PortOf is the sysfs port name of a pool device ("" if not found), using
// the same matching as ResetUSB: serial when unique, else index.
func PortOf(d Device) string {
	devs := rtlDevices("/sys")
	n, pick := 0, ""
	for _, u := range devs {
		if d.Serial != "" && u.serial == d.Serial {
			n++
			pick = u.port
		}
	}
	if n == 1 {
		return pick
	}
	if d.Index >= 0 && d.Index < len(devs) {
		return devs[d.Index].port
	}
	return ""
}
