// Command scanner is SpectraNode's scanner: it hops through the signals our
// frequency database says are near us, captures whatever breaks squelch,
// records and transcribes it, and shares every dongle it has with the pass
// recorder (which always wins). It also serves the live FFT spectrum and
// waterfall, and the frequency database search.
//
//	scanner                         run the service
//	scanner dongles                 list RTL-SDRs
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sworrl/spectranode/internal/bus"
	"github.com/sworrl/spectranode/internal/env"
	"github.com/sworrl/spectranode/internal/sdrpool"
)

type config struct {
	Lat, Lon float64
	GPSTopic string

	DataDir  string
	HTTPAddr string
	MQTT     bool

	// dongles
	SDRs        []string // which dongles this scanner may use ("" = all)
	RecorderSDR string   // the pass recorder's dongle (default for the passes task)
	ADSBSDR     string   // the dongle on the 1090 antenna (default for the adsb+uat task)
	VoiceSDR    string   // a dongle whose default task is the voice watch (VOICE_SDR; blank = none)
	RecorderURL string
	FailSafe    bool
	Blackouts   []sdrpool.Window
	PortBase    int
	Gain        int // tenths of dB, -1 = auto
	PPM         int

	// scanning
	Autostart  bool
	RadiusKm   float64
	Categories []string
	Favorites  []int64
	Lockouts   []int64
	SquelchDB  float64
	Rate       int
	Settle     time.Duration
	Hang       time.Duration
	MaxCapture time.Duration
	MinCapture time.Duration
	Cooldown   time.Duration
	Record     bool
	Clips      clipPolicy // how long clip audio is kept (retention.go)
	Transcribe bool
	WhisperURL string
	TripURL    string // the hub console, for reach-filtered repeaters (voice watch)

	// background duty cycle
	DutyOn        bool
	DutyWeights   map[string]int
	DutySlot      time.Duration // listening/updating slot length
	MapEvery      time.Duration // at most one wide sweep per this
	MapBinHz      int64
	HeardDB       float64 // SNR that counts as "heard"
	ClipSeconds   time.Duration
	WxEvery       time.Duration // a long NOAA Weather Radio listen at most this often
	WxListen      time.Duration // fixed listen length when no transcripts are available
	WxListenMax   time.Duration // cap on a novelty-driven listen
	SensorsEvery  time.Duration // an rtl_433 listen for nearby weather stations at most this often
	SensorsListen time.Duration // and this long

	// frequency database
	DBRefresh time.Duration
	DBOffline bool
	UserAgent string
	RBToken   string
	RBUA      string
	RBStates  []string
	RBCountry string
}

func loadConfig() (config, error) {
	var errs env.Errors
	var c config
	var err error
	c.Lat, err = env.Float("STATION_LAT", 0)
	errs.Add(err)
	c.Lon, err = env.Float("STATION_LON", 0)
	errs.Add(err)
	c.GPSTopic = env.String("SCANNER_GPS_TOPIC", "")
	c.DataDir = env.String("DATA_DIR", "/data")
	c.HTTPAddr = env.String("HTTP_ADDR", ":8080")
	c.MQTT, err = env.Bool("MQTT_ENABLED", true)
	errs.Add(err)

	c.SDRs = env.List("SCANNER_SDRS", nil)
	c.RecorderSDR = env.String("RECORDER_SDR", "0")
	c.ADSBSDR = env.String("ADSB_SDR", "")
	c.VoiceSDR = env.String("VOICE_SDR", "")
	c.RecorderURL = env.String("RECORDER_URL", "http://127.0.0.1:8081")
	c.FailSafe, err = env.Bool("RECORDER_FAILSAFE", true)
	errs.Add(err)
	if b := env.String("SCANNER_BLACKOUTS", ""); b != "" {
		c.Blackouts, err = sdrpool.ParseWindows(b)
		errs.Add(err)
	}
	c.PortBase, err = env.Int("RTL_TCP_PORT_BASE", 17000)
	errs.Add(err)
	gain := env.String("SCANNER_GAIN", "auto")
	c.Gain = -1
	if gain != "auto" && gain != "" {
		g, perr := strconv.ParseFloat(gain, 64)
		if perr != nil {
			errs.Add(fmt.Errorf("SCANNER_GAIN: %w", perr))
		}
		c.Gain = int(g*10 + 0.5)
	}
	c.PPM, err = env.Int("SCANNER_PPM", 0)
	errs.Add(err)

	c.Autostart, err = env.Bool("SCANNER_AUTOSTART", false)
	errs.Add(err)
	c.RadiusKm, err = env.Float("SCANNER_RADIUS_KM", 100)
	errs.Add(err)
	c.Categories = env.List("SCANNER_CATEGORIES", []string{"nwr", "ham_repeater", "ham_simplex", "aviation", "marine", "public_safety", "business", "gmrs", "frs", "murs", "aprs"})
	c.Favorites = mhzList(env.List("SCANNER_FAVORITES", nil), &errs)
	c.Lockouts = mhzList(env.List("SCANNER_LOCKOUTS", nil), &errs)
	c.SquelchDB, err = env.Float("SCANNER_SQUELCH_DB", 10)
	errs.Add(err)
	c.Rate, err = env.Int("SCANNER_RATE", 2_400_000)
	errs.Add(err)
	c.Settle, err = env.Duration("SCANNER_SETTLE", 60*time.Millisecond)
	errs.Add(err)
	c.Hang, err = env.Duration("SCANNER_HANG", 2*time.Second)
	errs.Add(err)
	c.MaxCapture, err = env.Duration("SCANNER_MAX_CAPTURE", 60*time.Second)
	errs.Add(err)
	c.MinCapture, err = env.Duration("SCANNER_MIN_CAPTURE", time.Second)
	errs.Add(err)
	c.Cooldown, err = env.Duration("SCANNER_COOLDOWN", 5*time.Minute)
	errs.Add(err)
	c.Record, err = env.Bool("SCANNER_RECORD", true)
	errs.Add(err)
	c.Clips.Keep, err = env.Duration("AUDIO_KEEP", 30*24*time.Hour)
	errs.Add(err)
	maxMB, err := env.Int("AUDIO_MAX_MB", 4000)
	errs.Add(err)
	c.Clips.MaxMB = int64(maxMB)
	c.Clips.DryRun, err = env.Bool("RETAIN_DRY_RUN", false)
	errs.Add(err)
	c.WhisperURL = strings.TrimRight(env.String("WHISPER_URL", ""), "/")
	c.TripURL = strings.TrimRight(env.String("TRIP_URL", ""), "/")
	c.Transcribe, err = env.Bool("SCANNER_TRANSCRIBE", true)
	errs.Add(err)

	c.DutyOn, err = env.Bool("DUTY_CYCLE", true)
	errs.Add(err)
	c.DutyWeights, err = parseWeights(env.String("DUTY_WEIGHTS", "mapping=1,updating=1,transcribing=1,listening=3"))
	errs.Add(err)
	c.DutySlot, err = env.Duration("DUTY_SLOT", 3*time.Minute)
	errs.Add(err)
	c.MapEvery, err = env.Duration("DUTY_MAP_EVERY", 10*time.Minute)
	errs.Add(err)
	mapBin, err := env.Int("DUTY_MAP_BIN_HZ", 100_000)
	errs.Add(err)
	c.MapBinHz = int64(mapBin)
	c.HeardDB, err = env.Float("DUTY_HEARD_DB", 8)
	errs.Add(err)
	c.ClipSeconds, err = env.Duration("DUTY_CLIP", 20*time.Second)
	errs.Add(err)
	c.WxEvery, err = env.Duration("DUTY_WEATHER_EVERY", 30*time.Minute)
	errs.Add(err)
	c.WxListen, err = env.Duration("DUTY_WEATHER_LISTEN", 6*time.Minute)
	errs.Add(err)
	c.WxListenMax, err = env.Duration("DUTY_WEATHER_LISTEN_MAX", 10*time.Minute)
	errs.Add(err)
	c.SensorsEvery, err = env.Duration("DUTY_SENSORS_EVERY", 15*time.Minute)
	errs.Add(err)
	c.SensorsListen, err = env.Duration("DUTY_SENSORS_LISTEN", 4*time.Minute)
	errs.Add(err)

	c.DBRefresh, err = env.Duration("FREQDB_REFRESH", 7*24*time.Hour)
	errs.Add(err)
	c.DBOffline, err = env.Bool("FREQDB_OFFLINE", false)
	errs.Add(err)
	c.UserAgent = env.String("FREQDB_USER_AGENT", "SpectraNode-freqdb/1.0 (+https://github.com/sworrl/spectranode)")
	c.RBToken = env.String("REPEATERBOOK_TOKEN", "")
	c.RBUA = env.String("REPEATERBOOK_USER_AGENT", "")
	c.RBStates = env.List("REPEATERBOOK_STATES", nil)
	c.RBCountry = env.String("REPEATERBOOK_COUNTRY", "United States")
	if c.Lat == 0 && c.Lon == 0 && c.GPSTopic == "" {
		errs.Add(errors.New("set STATION_LAT/STATION_LON or SCANNER_GPS_TOPIC"))
	}
	return c, errs.Err()
}

func parseWeights(s string) (map[string]int, error) {
	w := map[string]int{"mapping": 0, "updating": 0, "transcribing": 0, "listening": 0}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		if _, known := w[k]; !known {
			return nil, fmt.Errorf("DUTY_WEIGHTS: unknown duty %q", k)
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("DUTY_WEIGHTS: %s=%q", k, v)
		}
		w[k] = n
	}
	return w, nil
}

func mhzList(items []string, errs *env.Errors) []int64 {
	var out []int64
	for _, s := range items {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			errs.Add(fmt.Errorf("frequency %q: %w", s, err))
			continue
		}
		out = append(out, int64(v*1e6+0.5))
	}
	return out
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 && os.Args[1] == "dongles" {
		ds, err := sdrpool.Enumerate(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for _, d := range ds {
			fmt.Printf("%s\tindex %d\tserial %s\t%s\n", d.ID, d.Index, d.Serial, d.Name)
		}
		return
	}
	cfg, err := loadConfig()
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	svc, err := newService(ctx, cfg, log)
	if err != nil {
		log.Error("start", "err", err)
		os.Exit(1)
	}
	if cfg.MQTT {
		b, err := bus.Connect(bus.ConfigFromEnv("scanner"), log)
		if err != nil {
			log.Error("mqtt", "err", err)
			os.Exit(1)
		}
		defer b.Close()
		svc.attachBus(b)
	}
	go svc.run(ctx)
	if err := svc.serveHTTP(ctx); err != nil {
		log.Error("http", "err", err)
		os.Exit(1)
	}
}
