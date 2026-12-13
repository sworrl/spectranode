package sdrpool

// USB recovery on the machine the scanner runs on (the VM): list RTL
// dongles by their sysfs port name, and the three software ways to knock
// a wedged one loose, lightest first:
//
//	ResetPort    USBDEVFS_RESET: a bus reset of that one device; it
//	             re-enumerates in place (same as ResetUSB, by port)
//	Reauthorize  sysfs authorized 0 then 1: the kernel drops the device
//	             (every interface unbound) and probes it again
//	Rebind       unbind the device from the usb driver and bind it back
//
// None of these cuts VBUS. A dongle whose chip has locked up hard, or that
// fell off the bus entirely, needs its port power-cycled (a hub with real
// per-port power switching) or a physical replug.
//
// Reading uses /sys. Writing needs a writable sysfs: in the scanner
// container /sys is read-only, so the compose file mounts the USB parts of
// the host's sysfs at /hostsys (USB_SYSFS_RW overrides).

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// RTL2832U ROM defaults: what the chip enumerates as when its EEPROM did
// not load (seen after a replug).
const (
	ROMSerial = "77771111153705700"
	ROMPID    = "2832"
)

// USBDev is one RTL dongle as sysfs shows it.
type USBDev struct {
	Port         string `json:"port"` // sysfs name, e.g. "4-1" or "1-10.4"
	Bus          int    `json:"bus"`
	Dev          int    `json:"dev"`
	VIDPID       string `json:"vid_pid"`
	Serial       string `json:"serial"`
	Manufacturer string `json:"manufacturer"`
	Product      string `json:"product"`
	Authorized   bool   `json:"authorized"`
	Driver       string `json:"driver,omitempty"`
}

// ROMDefault: the dongle came up without its EEPROM (0bda:2832 or the
// RTL2832U ROM serial).
func (u USBDev) ROMDefault() bool {
	return strings.HasSuffix(u.VIDPID, ":"+ROMPID) || u.Serial == ROMSerial
}

var portName = regexp.MustCompile(`^\d+-\d+(\.\d+)*$`)

// ValidPort says whether s is a USB device port name (not an interface or
// a root hub).
func ValidPort(s string) bool { return portName.MatchString(s) }

// ListRTL lists RTL dongles under sysfs (normally "/sys"), sorted by port.
func ListRTL(sysfs string) []USBDev {
	paths, _ := filepath.Glob(filepath.Join(sysfs, "bus/usb/devices/*"))
	var out []USBDev
	for _, p := range paths {
		name := filepath.Base(p)
		if !ValidPort(name) {
			continue
		}
		vid := readTrim(filepath.Join(p, "idVendor"))
		pid := readTrim(filepath.Join(p, "idProduct"))
		if !rtlIDs[vid+":"+pid] {
			continue
		}
		b, _ := strconv.Atoi(readTrim(filepath.Join(p, "busnum")))
		d, _ := strconv.Atoi(readTrim(filepath.Join(p, "devnum")))
		u := USBDev{Port: name, Bus: b, Dev: d, VIDPID: vid + ":" + pid, Serial: readTrim(filepath.Join(p, "serial")),
			Manufacturer: readTrim(filepath.Join(p, "manufacturer")), Product: readTrim(filepath.Join(p, "product")),
			Authorized: readTrim(filepath.Join(p, "authorized")) != "0"}
		if l, err := os.Readlink(filepath.Join(p, "driver")); err == nil {
			u.Driver = filepath.Base(l)
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

// GuestPort is the last number of a port name ("4-2" → "2", "1-10.4" → "4").
func GuestPort(port string) string {
	_, rest, ok := strings.Cut(port, "-")
	if !ok {
		return ""
	}
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		return rest[i+1:]
	}
	return rest
}

// RWRoot is the writable sysfs: USB_SYSFS_RW, else /hostsys when mounted,
// else /sys.
func RWRoot() string {
	if v := os.Getenv("USB_SYSFS_RW"); v != "" {
		return v
	}
	if st, err := os.Stat("/hostsys/bus/usb/devices"); err == nil && st.IsDir() {
		return "/hostsys"
	}
	return "/sys"
}

func devDir(root, port string) (string, error) {
	if !ValidPort(port) {
		return "", fmt.Errorf("bad USB port %q", port)
	}
	d := filepath.Join(root, "bus/usb/devices", port)
	if _, err := os.Stat(filepath.Join(d, "idVendor")); err != nil {
		return "", fmt.Errorf("nothing on USB port %s", port)
	}
	return d, nil
}

// ResetPort issues USBDEVFS_RESET to the device on a port.
func ResetPort(port string) error {
	d, err := devDir("/sys", port)
	if err != nil {
		return err
	}
	b, _ := strconv.Atoi(readTrim(filepath.Join(d, "busnum")))
	n, _ := strconv.Atoi(readTrim(filepath.Join(d, "devnum")))
	return resetNode(fmt.Sprintf("/dev/bus/usb/%03d/%03d", b, n))
}

func resetNode(path string) error {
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

// Reauthorize writes 0 then 1 to the device's authorized file.
func Reauthorize(port string) error {
	d, err := devDir(RWRoot(), port)
	if err != nil {
		return err
	}
	f := filepath.Join(d, "authorized")
	if err := os.WriteFile(f, []byte("0"), 0); err != nil {
		return fmt.Errorf("deauthorize %s: %w", port, sysfsHint(err))
	}
	time.Sleep(1500 * time.Millisecond)
	if err := os.WriteFile(f, []byte("1"), 0); err != nil {
		return fmt.Errorf("reauthorize %s (it is now deauthorized, write 1 to %s): %w", port, f, sysfsHint(err))
	}
	return nil
}

// Rebind unbinds the device from the usb driver and binds it again.
func Rebind(port string) error {
	root := RWRoot()
	if _, err := devDir(root, port); err != nil {
		return err
	}
	drv := filepath.Join(root, "bus/usb/drivers/usb")
	if err := os.WriteFile(filepath.Join(drv, "unbind"), []byte(port), 0); err != nil {
		return fmt.Errorf("unbind %s: %w", port, sysfsHint(err))
	}
	time.Sleep(1500 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(drv, "bind"), []byte(port), 0); err != nil {
		return fmt.Errorf("bind %s (it is unbound now): %w", port, sysfsHint(err))
	}
	return nil
}

func sysfsHint(err error) error {
	if errors.Is(err, syscall.EROFS) || errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w (sysfs is read-only here: mount the host's /sys/bus/usb and /sys/devices/pci0000:00 at /hostsys)", err)
	}
	return err
}
