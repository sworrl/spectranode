// Command iss-sstv tracks the ISS with SGP4, records every usable pass
// through rtl_fm (437.550 MHz by default, where ARISS has sent Robot 36
// since late 2025), decodes Robot 36 and PD-mode SSTV images in pure Go,
// and serves them over HTTP and MQTT.
//
// Subcommands (for bench testing without a pass overhead):
//
//	iss-sstv                      run the service
//	iss-sstv passes               print upcoming passes and exit
//	iss-sstv decode in.wav [dir]  decode a recording (.wav, .flac, .wav.zst) to PNGs
//	iss-sstv restore in out       write a compressed pass file back as the original
package main

import (
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/lossless"
	"github.com/sworrl/spectranode/internal/orbit"
	"github.com/sworrl/spectranode/internal/sstv"
)

type config struct {
	Observer orbit.Observer
	TLEURL   string
	TLEEvery time.Duration

	MinMaxEl  float64 // skip passes peaking below this
	HorizonEl float64 // start/stop recording at this elevation
	PreRoll   time.Duration

	Enabled    bool
	FreqHz     int
	Device     string
	RoleURL    string // the scanner's /api/sdr/role/passes: which dongle has the passes task
	Gain       string
	PPM        int
	RTLFMArgs  []string // overrides the built-in argument list
	SampleRate int      // audio rate written to the WAV
	ChannelHz  int      // rtl_fm demodulator bandwidth; wider than SampleRate to cover Doppler
	KeepAudio  bool
	// Doppler-tracked SSTV: record IQ, demodulate afterwards along the
	// predicted Doppler curve in a narrow channel.
	SSTVDoppler  bool
	SSTVIQRate   int
	SSTVChannels []float64
	SurveyGain   string // fixed gain so surveys are comparable

	TLEBase     string // Celestrak gp.php, queried by catalogue number
	RecordLRPT  bool
	RecordFM    bool
	MeteorM23Hz int64
	MeteorM24Hz int64
	LRPTMinEl   float64
	FMMinEl     float64
	LRPTRate    int    // rtl_sdr sample rate
	LRPTGain    string // fixed: LRPT is weak and the AGC hunts
	LRPTCenter  int64  // rtl_sdr centre: between both Meteor channels
	KeepIQ      bool
	MaxAudioMB  int64 // FM/SSTV audio kept, oldest deleted first

	Retain retainPolicy // what pass files are kept (retention.go)

	GPSTopic string // retained node-agent position topic; overrides STATION_*

	DataDir  string
	HTTPAddr string
	BaseURL  string
	MQTT     bool
}

func loadConfig() (config, error) {
	var errs env.Errors
	var c config
	var err error
	c.Observer.LatDeg, err = env.Float("STATION_LAT", 0)
	errs.Add(err)
	c.Observer.LonDeg, err = env.Float("STATION_LON", 0)
	errs.Add(err)
	c.Observer.AltM, err = env.Float("STATION_ALT_M", 0)
	errs.Add(err)
	c.GPSTopic = env.String("ISS_GPS_TOPIC", "")
	if c.Observer.LatDeg == 0 && c.Observer.LonDeg == 0 && c.GPSTopic == "" {
		errs.Add(errors.New("set STATION_LAT/STATION_LON, or ISS_GPS_TOPIC to follow a GPS"))
	}
	c.TLEURL = env.String("ISS_TLE_URL", "https://celestrak.org/NORAD/elements/gp.php?CATNR=25544&FORMAT=TLE")
	c.TLEEvery, err = env.Duration("ISS_TLE_REFRESH", 12*time.Hour)
	errs.Add(err)
	c.MinMaxEl, err = env.Float("ISS_MIN_MAX_EL", 15)
	errs.Add(err)
	c.HorizonEl, err = env.Float("ISS_HORIZON_EL", 0)
	errs.Add(err)
	c.PreRoll, err = env.Duration("ISS_PRE_ROLL", 30*time.Second)
	errs.Add(err)
	c.Enabled, err = env.Bool("SSTV_ENABLED", true)
	errs.Add(err)
	c.FreqHz, err = env.Int("SSTV_FREQ_HZ", 437_550_000)
	errs.Add(err)
	c.Device = env.String("RTL_DEVICE", "0")
	c.RoleURL = env.String("SDR_ROLE_URL", "")
	c.Gain = env.String("RTL_GAIN", "")
	c.PPM, err = env.Int("RTL_PPM", 0)
	errs.Add(err)
	if a := env.String("RTL_FM_ARGS", ""); a != "" {
		c.RTLFMArgs = strings.Fields(a)
	}
	c.SampleRate, err = env.Int("SSTV_SAMPLE_RATE", 48000)
	errs.Add(err)
	c.ChannelHz, err = env.Int("SSTV_CHANNEL_HZ", 0) // 0: 48 kHz on 2 m, 64 kHz on 70 cm
	errs.Add(err)
	c.TLEBase = env.String("SAT_TLE_BASE", "https://celestrak.org/NORAD/elements/gp.php")
	c.RecordLRPT, err = env.Bool("REC_LRPT", true)
	errs.Add(err)
	c.RecordFM, err = env.Bool("REC_FM", true)
	errs.Add(err)
	m3, err := env.Int("METEOR_M2_3_HZ", 137_900_000)
	errs.Add(err)
	m4, err := env.Int("METEOR_M2_4_HZ", 137_900_000)
	errs.Add(err)
	c.MeteorM23Hz, c.MeteorM24Hz = int64(m3), int64(m4)
	c.LRPTMinEl, err = env.Float("LRPT_MIN_EL", 20)
	errs.Add(err)
	c.FMMinEl, err = env.Float("FM_MIN_EL", 25)
	errs.Add(err)
	c.LRPTRate, err = env.Int("LRPT_SAMPLE_RATE", 1_024_000)
	errs.Add(err)
	ctr, err := env.Int("LRPT_CENTER_HZ", 137_500_000)
	errs.Add(err)
	c.LRPTCenter = int64(ctr)
	c.LRPTGain = env.String("LRPT_GAIN", "49.6")
	c.KeepIQ, err = env.Bool("LRPT_KEEP_IQ", false)
	errs.Add(err)
	mb, err := env.Int("REC_AUDIO_MAX_MB", 4000)
	errs.Add(err)
	c.MaxAudioMB = int64(mb)
	c.SurveyGain = env.String("SURVEY_GAIN", "40")
	c.SSTVDoppler, err = env.Bool("SSTV_DOPPLER", true)
	errs.Add(err)
	c.SSTVIQRate, err = env.Int("SSTV_IQ_RATE", 250_000)
	errs.Add(err)
	for _, f := range env.List("SSTV_CHANNELS_HZ", []string{"16000", "28000"}) {
		v, perr := strconv.ParseFloat(f, 64)
		if perr != nil || v < 6000 || v > 100000 {
			errs.Add(fmt.Errorf("SSTV_CHANNELS_HZ: bad width %q", f))
			continue
		}
		c.SSTVChannels = append(c.SSTVChannels, v)
	}
	c.KeepAudio, err = env.Bool("SSTV_KEEP_AUDIO", false)
	errs.Add(err)
	c.Retain.Grace, err = env.Duration("RETAIN_GRACE", 24*time.Hour)
	errs.Add(err)
	c.Retain.HeardDB, err = env.Float("RETAIN_HEARD_DB", 0.40)
	errs.Add(err)
	c.Retain.DryRun, err = env.Bool("RETAIN_DRY_RUN", false)
	errs.Add(err)
	iqMB, err := env.Int("REC_IQ_MAX_MB", 12000)
	errs.Add(err)
	c.Retain.IQMaxMB = int64(iqMB)
	if len(c.SSTVChannels) == 0 {
		errs.Add(errors.New("SSTV_CHANNELS_HZ: at least one width"))
	}
	c.DataDir = env.String("DATA_DIR", "/data")
	c.HTTPAddr = env.String("HTTP_ADDR", ":8080")
	c.BaseURL = strings.TrimRight(env.String("PUBLIC_BASE_URL", ""), "/")
	c.MQTT, err = env.Bool("MQTT_ENABLED", true)
	errs.Add(err)
	return c, errs.Err()
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 0:
		err = run(log)
	case args[0] == "decode" && len(args) >= 2:
		dir := "."
		if len(args) >= 3 {
			dir = args[2]
		}
		err = decodeCmd(args[1], dir)
	case args[0] == "passes":
		err = passesCmd()
	case args[0] == "heard" && len(args) >= 2:
		// heard <audio.wav> [recording start, RFC3339]: FM quieting windows
		var start time.Time
		if len(args) >= 3 {
			start, _ = time.Parse(time.RFC3339, args[2])
		}
		err = quietingCmd(args[1], start)
	case args[0] == "restore" && len(args) == 3:
		// restore <stored file> <out>: the original bytes of a compressed
		// pass file (x.cu8.flac or x.cu8.zst to raw IQ, x.flac or
		// x.wav.zst to the WAV), e.g. to run SatDump or demod on it again.
		err = restoreCmd(args[1], args[2])
	case args[0] == "demod" && len(args) == 6:
		// Bench test of the IQ demodulator on a terrestrial FM signal:
		// demod <in.cu8> <out.wav> <signal Hz> <tuned centre Hz> <channel Hz>
		err = demodCmd(args[1:])
	default:
		fmt.Fprintln(os.Stderr, "usage: iss-sstv [passes | decode <in.wav> [outdir] | restore <stored> <out> | demod <in.cu8> <out.wav> <hz> <centre-hz> <channel-hz>]")
		os.Exit(2)
	}
	if err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	for _, d := range []string{"images", "audio", "iq", "satdump"} {
		if err := os.MkdirAll(filepath.Join(cfg.DataDir, d), 0o755); err != nil {
			return err
		}
	}
	svc := newService(cfg, log)
	if cfg.MQTT {
		b, err := bus.Connect(bus.ConfigFromEnv("iss"), log)
		if err != nil {
			return err
		}
		defer b.Close()
		svc.bus = b
		if err := b.Subscribe(b.Topic("cmd", "enable"), svc.onEnable); err != nil {
			return err
		}
		if cfg.GPSTopic != "" {
			if err := b.Subscribe(cfg.GPSTopic, svc.onGPS); err != nil {
				return err
			}
		}
	}
	svc.lossless = svc.newLossless()
	go svc.lossless.Run(ctx)
	errc := make(chan error, 1)
	go func() { errc <- svc.serveHTTP(ctx) }()
	go svc.run(ctx)
	select {
	case <-ctx.Done():
		log.Info("shutting down")
		return nil
	case err := <-errc:
		return err
	}
}

func decodeCmd(in, dir string) error {
	f, err := lossless.OpenAudio(context.Background(), in) // .wav, .flac or .wav.zst
	if err != nil {
		return err
	}
	defer f.Close()
	imgs, err := sstv.DecodeWAV(f, sstv.Options{})
	if err != nil {
		return err
	}
	if len(imgs) == 0 {
		fmt.Println("no SSTV images found")
		return nil
	}
	base := strings.TrimSuffix(filepath.Base(in), filepath.Ext(in))
	for i, im := range imgs {
		out := filepath.Join(dir, fmt.Sprintf("%s-%d-%s.png", base, i+1, im.Mode.Name))
		o, err := os.Create(out)
		if err != nil {
			return err
		}
		if err := png.Encode(o, im.Img); err != nil {
			o.Close()
			return err
		}
		if err := o.Close(); err != nil {
			return err
		}
		fmt.Printf("%s  %s\n", out, im)
	}
	return nil
}

func passesCmd() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	tle, err := orbit.Source{URL: cfg.TLEURL, CachePath: filepath.Join(cfg.DataDir, "iss.tle")}.Load(context.Background())
	if err != nil && tle.Line1 == "" {
		return err
	}
	obs := cfg.Observer
	if saved, ok := loadObserver(cfg.DataDir); ok {
		obs = saved
	}
	p, err := orbit.NewPredictor(tle, obs)
	if err != nil {
		return err
	}
	fmt.Printf("Observer %.4f, %.4f\nTLE epoch %s\n%-22s %-9s %-8s %s\n", obs.LatDeg, obs.LonDeg, tle.Epoch.Format(time.RFC3339), "AOS (UTC)", "max el", "dur", "az")
	for _, ps := range p.Passes(time.Now(), 48*time.Hour, cfg.HorizonEl) {
		mark := ""
		if ps.MaxElDeg < cfg.MinMaxEl {
			mark = "  (below ISS_MIN_MAX_EL, skipped)"
		}
		fmt.Printf("%-22s %5.1f°   %-8s %3.0f→%3.0f%s\n", ps.AOS.Format("2006-01-02 15:04:05"), ps.MaxElDeg,
			ps.Duration().Round(time.Second), ps.AOSAzDeg, ps.LOSAzDeg, mark)
	}
	return nil
}

func restoreCmd(in, out string) error {
	ctx := context.Background()
	if strings.Contains(filepath.Base(in), ".cu8.") {
		return lossless.RestoreIQ(ctx, in, out)
	}
	r, err := lossless.OpenAudio(ctx, in)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
