package main

// Digital and coded transmissions: the shape that rides on a Hit
// (Hit.Digital) and on /api/scanner/digital. The classifier (digital.go)
// fills Family/Label/Confidence/Evidence from the signal's math; an
// upstream decoder (decoders.go: dsd-fme, multimon-ng, direwolf) confirms
// the mode and fills Calls / Msgs. Nothing here is ever decrypted:
// Encrypted reports what the air interface says about itself.

// Digital is what a hit's carrier turned out to be.
type Digital struct {
	Family     string     `json:"family"`                 // dmr p25 nxdn dpmr ysf dstar m17 pocsag flex afsk1200 rtty cw dtmf selcall lora data unknown
	Label      string     `json:"label"`                  // "DMR", "P25 Phase 1", "4FSK 4800 sym/s (DMR/P25/YSF/NXDN)"
	Confidence float64    `json:"confidence"`             // 0..1
	Modulation string     `json:"modulation,omitempty"`   // 4FSK GMSK 2FSK AFSK OOK CSS
	SymbolRate float64    `json:"symbol_rate,omitempty"`  // estimated, symbols/s
	DevHz      float64    `json:"deviation_hz,omitempty"` // outer FSK deviation estimate
	TDMA       bool       `json:"tdma,omitempty"`         // 30 ms burst structure seen (DMR / P25 P2)
	Evidence   []string   `json:"evidence,omitempty"`     // plain reasons for the call
	Decoder    string     `json:"decoder,omitempty"`      // upstream tool that confirmed it, with version
	DecodeNote string     `json:"decode_note,omitempty"`  // "no sync", "decoder not installed", ...
	Encrypted  bool       `json:"encrypted"`
	Calls      []DigiCall `json:"calls,omitempty"`       // voice/data calls (DMR, P25, NXDN, dPMR, YSF, D-STAR, M17)
	Msgs       []DigiMsg  `json:"msgs,omitempty"`        // pager / packet / tone messages
	VoiceAudio string     `json:"voice_audio,omitempty"` // decoded vocoder audio file (see vocoder policy), under /api/scanner/audio/
}

// DigiCall is one call or burst a digital voice decoder reported.
type DigiCall struct {
	Mode    string `json:"mode"`           // DMR, P25P1, P25P2, NXDN48, NXDN96, dPMR, YSF, DSTAR, M17
	Slot    int    `json:"slot,omitempty"` // DMR / P25P2 TDMA slot 1 or 2
	CC      *int   `json:"color_code,omitempty"`
	NAC     string `json:"nac,omitempty"`  // P25 network access code, hex
	RAN     *int   `json:"ran,omitempty"`  // NXDN radio access number
	TG      string `json:"tg,omitempty"`   // talkgroup / destination / UR call
	Src     string `json:"src,omitempty"`  // radio id / source callsign
	Type    string `json:"type,omitempty"` // group private data csbk voice idle
	Enc     bool   `json:"enc"`
	AlgID   string `json:"alg_id,omitempty"`   // "0x21"
	AlgName string `json:"alg_name,omitempty"` // "ARC4 (Basic/Enhanced Privacy?)"
	KeyID   string `json:"key_id,omitempty"`
	Text    string `json:"text,omitempty"` // talker alias, D-STAR/YSF message (unencrypted only)
	Frames  int    `json:"frames,omitempty"`
}

// DigiMsg is one pager, packet or tone message.
type DigiMsg struct {
	Kind string   `json:"kind"`               // pocsag512 pocsag1200 pocsag2400 flex ax25 aprs dtmf eas zvei eia cw
	Addr string   `json:"addr,omitempty"`     // capcode, AX.25 SRC>DST,PATH
	Func string   `json:"func,omitempty"`     // POCSAG function bits / type
	Len  int      `json:"len,omitempty"`      // characters in the message
	Text string   `json:"text,omitempty"`     // content, only where lawful to keep (ham, APRS, EAS, DTMF)
	Held bool     `json:"withheld,omitempty"` // content seen but not stored (non-ham pager, ECPA)
	Lat  *float64 `json:"lat,omitempty"`      // APRS position
	Lon  *float64 `json:"lon,omitempty"`
}
