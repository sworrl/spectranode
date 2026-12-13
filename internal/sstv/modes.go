package sstv

// Family is the line layout an SSTV mode uses.
type Family int

const (
	// FamilyPD sends two image rows per sync pulse: Y(even row), R-Y,
	// B-Y (shared), Y(odd row). ARISS used PD120 on 145.800 MHz until 2025.
	FamilyPD Family = iota
	// FamilyRobot36 sends one row per sync: Y, then R-Y on even rows and
	// B-Y on odd rows, each shared with the neighbouring row. ARISS has
	// used Robot 36 on 437.550 MHz since late 2025.
	FamilyRobot36
)

// Mode describes one SSTV mode. PixelSec is the duration of one luma pixel.
type Mode struct {
	Name     string
	VIS      int
	Width    int
	Height   int
	PixelSec float64
	Family   Family
}

const (
	syncSec  = 0.020 // PD
	porchSec = 0.00208

	robotSyncSec     = 0.009
	robotPorchSec    = 0.003
	robotSepSec      = 0.0045 // 1500 Hz before R-Y, 2300 Hz before B-Y
	robotSepPorchSec = 0.0015
	robotChromaSec   = 0.044
)

// SyncSec is the length of the line sync pulse.
func (m Mode) SyncSec() float64 {
	if m.Family == FamilyRobot36 {
		return robotSyncSec
	}
	return syncSec
}

// LineSec is the duration of one sync-to-sync period.
func (m Mode) LineSec() float64 {
	if m.Family == FamilyRobot36 {
		return robotSyncSec + robotPorchSec + float64(m.Width)*m.PixelSec + robotSepSec + robotSepPorchSec + robotChromaSec
	}
	return syncSec + porchSec + 4*float64(m.Width)*m.PixelSec
}

// Lines is the number of sync periods in a full image.
func (m Mode) Lines() int {
	if m.Family == FamilyRobot36 {
		return m.Height
	}
	return m.Height / 2
}

var Modes = []Mode{
	{"Robot36", 8, 320, 240, 0.088 / 320, FamilyRobot36},
	{"PD50", 93, 320, 256, 0.000286, FamilyPD},
	{"PD90", 99, 320, 256, 0.000532, FamilyPD},
	{"PD120", 95, 640, 496, 0.000190, FamilyPD},
	{"PD160", 98, 512, 400, 0.000382, FamilyPD},
	{"PD180", 96, 640, 496, 0.000286, FamilyPD},
	{"PD240", 97, 640, 496, 0.000382, FamilyPD},
	{"PD290", 94, 800, 616, 0.000286, FamilyPD},
}

// ModeByName returns the named mode, or false.
func ModeByName(name string) (Mode, bool) {
	for _, m := range Modes {
		if m.Name == name {
			return m, true
		}
	}
	return Mode{}, false
}
