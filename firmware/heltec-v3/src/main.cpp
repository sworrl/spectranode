// SpectraNode LoRa node: Heltec WiFi LoRa 32 V3 (ESP32-S3 + SX1262 + 0.96" OLED).
//
// SPDX-License-Identifier: GPL-3.0-or-later
// The Meshtastic relaying below is ported from the Meshtastic firmware
// (https://github.com/meshtastic/firmware, v2.8.1, GPL-3.0), so this file is
// GPL-3.0 as well.
//
// The SX1262 is a packet radio, not an SDR: no IQ samples come out of it.
// What it can do for SpectraNode, receive-only (this firmware never
// transmits):
//
//   SWEEP  instantaneous RSSI stepped across a band (902-928 MHz by default,
//          150-960 MHz possible; the board's antenna match is for 863-928):
//          a coarse spectrum analyser with peak hold
//   MESH   every Meshtastic modem preset at its default US slot, found by
//          channel-activity detection (CAD) and received in full; presets
//          that carry traffic get most of the listening time
//   LORA   one fixed LoRa configuration (any freq / BW / SF / CR / sync)
//   PROBE  CAD over SF7-12 x BW 125/250/500 at one frequency: what kind of
//          LoRa, if any, is on it
//   METER  live RSSI on one frequency, for hunting with a directional antenna
//
// Everything goes to the host as JSON lines over USB serial (115200 baud);
// commands come back the same way (see handleCommand). The PRG button
// cycles the modes.

#include <Arduino.h>
#include <RadioLib.h>
#include <SPI.h>
#include <U8g2lib.h>
#include <WiFi.h>
#include <HTTPUpdate.h>
#include <WiFiMulti.h>
#include <Preferences.h>
#include <esp_mac.h>
#include <NimBLEDevice.h>

#ifndef SN_FW_VERSION
#define SN_FW_VERSION "dev"
#endif

// ---------------------------------------------------------------- pins (Heltec V3)
static const int PIN_VEXT = 36, PIN_LED = 35, PIN_BTN = 0;
static const int PIN_OLED_SDA = 17, PIN_OLED_SCL = 18, PIN_OLED_RST = 21;
static const int PIN_NSS = 8, PIN_SCK = 9, PIN_MOSI = 10, PIN_MISO = 11, PIN_RST = 12, PIN_BUSY = 13, PIN_DIO1 = 14;

SX1262 radio = new Module(PIN_NSS, PIN_DIO1, PIN_RST, PIN_BUSY);
U8G2_SSD1306_128X64_NONAME_F_HW_I2C oled(U8G2_R0, PIN_OLED_RST, PIN_OLED_SCL, PIN_OLED_SDA);

// ---------------------------------------------------------------- state
enum Mode { MODE_SWEEP, MODE_MESH, MODE_METER, MODE_LORA, MODE_PROBE, MODE_COUNT };
static const char* MODE_NAME[] = {"SWEEP", "MESH", "METER", "LORA", "PROBE"};
static const int BUTTON_MODES = 3;  // the PRG button cycles SWEEP, MESH, METER
Mode mode = MODE_MESH;

// Meshtastic modem presets at the US default slots (djb2(preset name) %
// channels; 902-928 MHz). Sync word 0x2B, 16-symbol preamble.
struct Preset {
  const char* name;
  const char* abbr;
  float freq, bw;
  uint8_t sf, cr;
  uint32_t pkts, cads, lastMs;
  float lastRssi;
};
Preset presets[] = {
    {"LongFast", "LF", 906.875, 250, 11, 5},       {"MediumFast", "MF", 913.125, 250, 9, 5},
    {"MediumSlow", "MS", 914.875, 250, 10, 5},     {"LongModerate", "LM", 912.8125, 125, 11, 8},
    {"LongSlow", "LS", 905.3125, 125, 12, 8},      {"VeryLongSlow", "VL", 926.03125, 62.5, 12, 8},
    {"ShortSlow", "SS", 920.625, 250, 8, 5},       {"ShortFast", "SF", 918.875, 250, 7, 5},
    {"ShortTurbo", "ST", 926.75, 500, 7, 5},
};
const int NPRESET = sizeof(presets) / sizeof(presets[0]);
int curPreset = -1;
int scanIdx = 0;
bool dwelling = false;
uint32_t dwellUntil = 0, scanUntil = 0, dwellStart = 0;
static const uint32_t DWELL_EXTEND_MS = 15000;  // each packet buys this much more listening
static const uint32_t DWELL_MAX_MS = 90000;     // then a 3 s scan of the other presets
String lastPreset = "";

// probe: CAD matrix at one frequency
float prFreq = 916.2;
const uint8_t PR_SF[] = {7, 8, 9, 10, 11, 12};
const float PR_BW[] = {125, 250, 500};
uint32_t prHits[6][3], prTries[6][3];
uint32_t prLastOut = 0;

// sweep
float swStart = 902.0, swStop = 928.0, swStep = 0.2;  // MHz
static const int SW_MAX = 512;
float swRssi[SW_MAX], swPeak[SW_MAX];
int swN = 0;
uint32_t swCount = 0, swMs = 0;

// lora (Meshtastic LongFast, US)
float loFreq = 906.875, loBw = 250.0;
uint8_t loSf = 11, loCr = 5, loSync = 0x2B;
volatile bool loFlag = false;
uint32_t loPkts = 0, loCrcErr = 0, loLastMs = 0;
float loLastRssi = 0, loLastSnr = 0;
int loLastLen = 0;
uint32_t loLastFrom = 0, loLastTo = 0, loLastId = 0;
uint8_t loLastHops = 0, loLastHopStart = 0, loLastChan = 0;

// meter
float mtFreq = 915.0, mtBw = 234.3;
float mtNow = -140, mtMin = 0, mtMax = -200, mtHist[128];
int mtHead = 0;
uint32_t mtLastOut = 0;

uint32_t lastHostMs = 0, bootMs = 0;
bool radioOk = false;
String radioErr;

// Bluetooth (defined in the Bluetooth section below)
extern bool bleOn, bleConnected;
extern uint32_t peerPackets;
int peersLive();
void bleAnnouncePacket(uint32_t from, uint32_t id, int preset, float rssi, float snr, uint8_t hop);

// ---------------------------------------------------------------- helpers
void IRAM_ATTR onPacket() { loFlag = true; }

bool hostLinked() { return lastHostMs && millis() - lastHostMs < 15000; }

void bleSend(const String& s);
void out(const String& s) {
  Serial.println(s);
  bleSend(s);
}

String fmtF(float v, int d) { return String(v, d); }

String uptime() {
  uint32_t s = (millis() - bootMs) / 1000;
  char b[16];
  if (s >= 3600) snprintf(b, sizeof b, "%luh%02lu", s / 3600, (s % 3600) / 60);
  else snprintf(b, sizeof b, "%lu:%02lu", s / 60, s % 60);
  return b;
}

// ---------------------------------------------------------------- radio setup
bool setupFSK(float freq, float rxBw) {
  // RX-only: power is irrelevant but must be valid. 1.8 V TCXO on the V3.
  int st = radio.beginFSK(freq, 4.8, 5.0, rxBw, 10, 16, 1.8, false);
  if (st != RADIOLIB_ERR_NONE) {
    radioErr = "FSK init " + String(st);
    return false;
  }
  radio.setRxBoostedGainMode(true);
  return true;
}

bool setupLoRa() {
  int st = radio.begin(loFreq, loBw, loSf, loCr, loSync, 10, 16, 1.8, false);
  if (st != RADIOLIB_ERR_NONE) {
    radioErr = "LoRa init " + String(st);
    return false;
  }
  radio.setRxBoostedGainMode(true);
  radio.setPacketReceivedAction(onPacket);
  loFlag = false;
  st = radio.startReceive();
  if (st != RADIOLIB_ERR_NONE) {
    radioErr = "LoRa rx " + String(st);
    return false;
  }
  return true;
}

void enterMode(Mode m) {
  mode = m;
  radio.clearPacketReceivedAction();
  radio.standby();
  radioErr = "";
  switch (mode) {
    case MODE_SWEEP:
      radioOk = setupFSK(swStart, 234.3);
      swN = min(SW_MAX, (int)((swStop - swStart) / swStep) + 1);
      for (int i = 0; i < swN; i++) swRssi[i] = swPeak[i] = -140;
      swCount = 0;
      break;
    case MODE_LORA:
      radioOk = setupLoRa();
      break;
    case MODE_MESH:
    case MODE_PROBE: {
      int st = radio.begin(presets[0].freq, presets[0].bw, presets[0].sf, presets[0].cr, 0x2B, 20, 16, 1.8, false);
      radioOk = st == RADIOLIB_ERR_NONE;
      if (!radioOk) radioErr = "LoRa init " + String(st);
      radio.setRxBoostedGainMode(true);
      radio.setPacketReceivedAction(onPacket);
      dwelling = false;
      scanUntil = 0;
      if (mode == MODE_PROBE) {
        memset(prHits, 0, sizeof prHits);
        memset(prTries, 0, sizeof prTries);
        prLastOut = millis();
      }
      break;
    }
    case MODE_METER:
      radioOk = setupFSK(mtFreq, mtBw) && radio.startReceive() == RADIOLIB_ERR_NONE;
      mtMin = 0;
      mtMax = -200;
      for (float& v : mtHist) v = -140;
      break;
    default:
      break;
  }
  out(String("{\"t\":\"mode\",\"mode\":\"") + MODE_NAME[mode] + "\",\"ok\":" + (radioOk ? "true" : "false") +
      (radioErr.length() ? ",\"error\":\"" + radioErr + "\"" : "") + "}");
}

// ---------------------------------------------------------------- work per mode
void doSweep() {
  uint32_t t0 = millis();
  String js = "{\"t\":\"sweep\",\"start\":" + fmtF(swStart, 3) + ",\"step\":" + fmtF(swStep, 3) + ",\"rssi\":[";
  for (int i = 0; i < swN; i++) {
    float f = swStart + i * swStep;
    radio.standby();
    radio.setFrequency(f);
    radio.startReceive();
    delayMicroseconds(700);  // RSSI settle after entering RX
    float r = radio.getRSSI(false);
    swRssi[i] = r;
    if (r > swPeak[i]) swPeak[i] = r;
    else swPeak[i] -= 0.05;  // slow decay so old peaks fade
    if (i) js += ",";
    js += fmtF(r, 1);
    if (Serial.available()) break;  // stay responsive to commands
  }
  js += "]}";
  swMs = millis() - t0;
  swCount++;
  out(js);
}

String hex8(uint32_t v) {
  char b[10];
  snprintf(b, sizeof b, "%08lx", (unsigned long)v);
  return b;
}

// applyLoRa reconfigures the modem without a full re-init (fast hops).
bool applyLoRa(float freq, float bw, uint8_t sf, uint8_t cr) {
  radio.standby();
  if (radio.setFrequency(freq) != RADIOLIB_ERR_NONE) return false;
  if (radio.setBandwidth(bw) != RADIOLIB_ERR_NONE) return false;
  if (radio.setSpreadingFactor(sf) != RADIOLIB_ERR_NONE) return false;
  if (radio.setCodingRate(cr) != RADIOLIB_ERR_NONE) return false;
  return true;
}

// ---------------------------------------------------------------- Meshtastic relaying
// Ported from the Meshtastic firmware v2.8.1 for the CLIENT role with
// rebroadcast_mode ALL (the defaults):
//   FloodingRouter::shouldFilterReceived / perhapsCancelDupe /
//     perhapsHandleUpgradedPacket                   duplicates and cancelling
//   NextHopRouter::perhapsRebroadcast               when and what to relay
//   RadioInterface::getTxDelayMsecWeighted, getCWsize,
//     computeSlotTimeMsec (CWmin 3, CWmax 8)        when to transmit
//   RadioLibInterface TRANSMIT_DELAY_COMPLETED       CAD before transmit
//   NodeDB nodeNum / getLastByteOfNodeNum           our identity
// The payload stays encrypted: a relay only rewrites the header (hop limit,
// next hop, relay node).
bool relayOn = true;
uint32_t myNode = 0;
uint8_t myByte = 0;
uint32_t relayed = 0, relayCanceled = 0, relayDupes = 0, relayDropped = 0;

struct Seen {
  uint32_t from, id;
  uint8_t hopLimit;
};
static const int SEEN_N = 128;  // PacketHistory keeps at least 100
Seen seenRing[SEEN_N];
int seenHead = 0, seenCount = 0;

int findSeen(uint32_t from, uint32_t id) {
  for (int i = 0; i < seenCount; i++)
    if (seenRing[i].from == from && seenRing[i].id == id) return i;
  return -1;
}

void markSeen(uint32_t from, uint32_t id, uint8_t hopLimit) {
  seenRing[seenHead] = {from, id, hopLimit};
  seenHead = (seenHead + 1) % SEEN_N;
  if (seenCount < SEEN_N) seenCount++;
}

struct PendingRelay {
  bool active;
  uint8_t buf[256];
  size_t len;
  uint32_t from, id;
  uint8_t hopLimitIn;  // hop limit of the copy we heard
  int preset;
  float snr;
  uint32_t txAfter, firstMs;
  uint8_t tries;
};
PendingRelay pend = {};

// slotTimeMsec: CAD of 2 symbols + half a symbol, plus propagation/turnaround.
float slotMs(const Preset& p) {
  float sym = (float)(1UL << p.sf) / p.bw;  // ms (bw in kHz)
  return max(2.25f, 2.5f) * sym + 0.2f + 0.4f + 7.0f;
}

// getCWsize: map(snr, -20, 10, CWmin, CWmax) with Arduino's integer map.
uint8_t cwSize(float snr) { return (uint8_t)constrain(map((long)snr, -20, 10, 3, 8), 3, 8); }

// getTxDelayMsecWeighted for a non-router: wait out the routers' window,
// then a random share of a window that grows with SNR (a node that heard it
// loud is probably close to the sender, so a farther node should go first).
uint32_t txDelay(const Preset& p, float snr) {
  float slot = slotMs(p);
  return (uint32_t)(2 * 8 * slot + random(0, 1L << cwSize(snr)) * slot);
}

// meshRx runs for every good packet heard on a Meshtastic preset.
void meshRx(const uint8_t* buf, size_t len, int preset, float snr) {
  if (len < 16 || preset < 0) return;
  uint32_t to = buf[0] | buf[1] << 8 | buf[2] << 16 | (uint32_t)buf[3] << 24;
  uint32_t from = buf[4] | buf[5] << 8 | buf[6] << 16 | (uint32_t)buf[7] << 24;
  uint32_t id = buf[8] | buf[9] << 8 | buf[10] << 16 | (uint32_t)buf[11] << 24;
  uint8_t hopLimit = buf[12] & 7, hopStart = buf[12] >> 5, nextHop = buf[14];
  bool samePending = pend.active && pend.from == from && pend.id == id;
  int si = findSeen(from, id);
  if (si >= 0) {
    relayDupes++;
    if (hopLimit > seenRing[si].hopLimit) {  // perhapsHandleUpgradedPacket
      seenRing[si].hopLimit = hopLimit;
      if (samePending && hopLimit > pend.hopLimitIn) {
        memcpy(pend.buf, buf, len);
        pend.len = len;
        pend.hopLimitIn = hopLimit;
        pend.buf[12] = (pend.buf[12] & ~7) | (hopLimit - 1);
        pend.buf[14] = 0;
        pend.buf[15] = myByte;
      }
      return;
    }
    bool repeated = hopStart > 0 && hopStart == hopLimit;  // the sender retrying a reliable send
    if (repeated) {
      if (!samePending) goto rebroadcast;
      return;
    }
    if (samePending) {  // perhapsCancelDupe: someone else relayed it first (CLIENT cancels)
      pend.active = false;
      relayCanceled++;
      out("{\"t\":\"relay_cancel\",\"from\":\"" + hex8(from) + "\",\"id\":\"" + hex8(id) + "\"}");
    }
    return;
  }
  markSeen(from, id, hopLimit);
rebroadcast:
  // perhapsRebroadcast
  if (!relayOn || from == myNode || to == myNode || to == 1 /* NODENUM_BROADCAST_NO_LORA */ || hopLimit == 0 || id == 0) return;
  if (nextHop != 0 && nextHop != myByte) return;  // routed to someone else
  if (pend.active) {
    relayDropped++;  // one at a time; the newer packet waits its turn by being dropped
    return;
  }
  memcpy(pend.buf, buf, len);
  pend.len = len;
  pend.buf[12] = (pend.buf[12] & ~7) | (hopLimit - 1);  // hop_limit--
  pend.buf[14] = 0;                                     // NO_NEXT_HOP_PREFERENCE: we keep no route table
  pend.buf[15] = myByte;                                // relay_node = us
  pend.from = from, pend.id = id, pend.hopLimitIn = hopLimit;
  pend.preset = preset, pend.snr = snr, pend.tries = 0;
  pend.firstMs = millis();
  pend.txAfter = millis() + txDelay(presets[preset], snr);
  pend.active = true;
}

// relayService transmits a due relay: CAD first, back off if the channel is busy.
void relayService() {
  if (!pend.active || (int32_t)(millis() - pend.txAfter) < 0) return;
  Preset& p = presets[pend.preset];
  if (curPreset != pend.preset) {
    applyLoRa(p.freq, p.bw, p.sf, p.cr);
    curPreset = pend.preset;
  }
  if (radio.scanChannel() == RADIOLIB_LORA_DETECTED) {  // isChannelActive: receive first, try again later
    if (++pend.tries > 8) {
      pend.active = false;
      relayDropped++;
      return;
    }
    pend.txAfter = millis() + txDelay(p, pend.snr);
    loFlag = false;
    radio.startReceive();
    return;
  }
  digitalWrite(PIN_LED, HIGH);
  int st = radio.transmit(pend.buf, pend.len);
  pend.active = false;
  if (st == RADIOLIB_ERR_NONE) {
    relayed++;
    out("{\"t\":\"relay\",\"preset\":\"" + String(p.name) + "\",\"from\":\"" + hex8(pend.from) + "\",\"id\":\"" + hex8(pend.id) +
        "\",\"hop_limit\":" + String(pend.buf[12] & 7) + ",\"len\":" + String(pend.len) + ",\"waited_ms\":" + String(millis() - pend.firstMs) + "}");
  } else {
    relayDropped++;
  }
  loFlag = false;
  radio.startReceive();
}

// receivePacket reads a finished packet and reports it.
void receivePacket(const char* preset, float freq, float bw, uint8_t sf, int presetIdx = -1) {
  size_t len = radio.getPacketLength();
  uint8_t buf[256];
  int st = radio.readData(buf, min(len, sizeof(buf)));
  float rssi = radio.getRSSI(), snr = radio.getSNR();
  if (st == RADIOLIB_ERR_CRC_MISMATCH) {
    loCrcErr++;
    out("{\"t\":\"lora_crc\",\"preset\":\"" + String(preset) + "\",\"freq\":" + fmtF(freq, 4) + ",\"rssi\":" + fmtF(rssi, 1) + ",\"snr\":" + fmtF(snr, 1) + "}");
    return;
  }
  if (st != RADIOLIB_ERR_NONE) return;
  loPkts++;
  loLastMs = millis();
  loLastRssi = rssi;
  loLastSnr = snr;
  loLastLen = len;
  lastPreset = preset;
  digitalWrite(PIN_LED, HIGH);
  String hex;
  hex.reserve(len * 2);
  for (size_t i = 0; i < len; i++) {
    char b[3];
    snprintf(b, sizeof b, "%02x", buf[i]);
    hex += b;
  }
  String js = "{\"t\":\"lora\",\"preset\":\"" + String(preset) + "\",\"freq\":" + fmtF(freq, 4) + ",\"sf\":" + sf + ",\"bw\":" + fmtF(bw, 1) +
              ",\"rssi\":" + fmtF(rssi, 1) + ",\"snr\":" + fmtF(snr, 1) + ",\"len\":" + len + ",\"hex\":\"" + hex + "\"";
  // Meshtastic radio header (16 bytes, little-endian, not encrypted).
  if (len >= 16) {
    loLastTo = buf[0] | buf[1] << 8 | buf[2] << 16 | (uint32_t)buf[3] << 24;
    loLastFrom = buf[4] | buf[5] << 8 | buf[6] << 16 | (uint32_t)buf[7] << 24;
    loLastId = buf[8] | buf[9] << 8 | buf[10] << 16 | (uint32_t)buf[11] << 24;
    loLastHops = buf[12] & 0x07;
    loLastHopStart = (buf[12] >> 5) & 0x07;
    loLastChan = buf[13];
    js += ",\"mesh\":{\"to\":\"" + hex8(loLastTo) + "\",\"from\":\"" + hex8(loLastFrom) + "\",\"id\":\"" + hex8(loLastId) +
          "\",\"hop_limit\":" + loLastHops + ",\"hop_start\":" + loLastHopStart + ",\"want_ack\":" + ((buf[12] & 0x08) ? "true" : "false") +
          ",\"channel\":" + loLastChan + "}";
  }
  out(js + "}");
  if (len >= 16) bleAnnouncePacket(loLastFrom, loLastId, presetIdx, rssi, snr, loLastHops);
  meshRx(buf, len, presetIdx, snr);
}

void doLoRa() {
  if (!loFlag) return;
  loFlag = false;
  receivePacket("custom", loFreq, loBw, loSf);
  radio.startReceive();
}

void serviceIO();

// listenFor waits for a packet whose preamble CAD just saw: long enough for
// the preamble, header and a typical Meshtastic payload.
void listenFor(Preset& p) {
  float sym = (float)(1UL << p.sf) / (p.bw * 1000.0f) * 1000.0f;  // ms
  uint32_t timeout = (uint32_t)(24 * sym) + 1500 + (uint32_t)(sym * 40);
  loFlag = false;
  radio.startReceive();
  uint32_t t0 = millis();
  while (millis() - t0 < timeout) {
    if (loFlag) {
      loFlag = false;
      p.pkts++;
      p.lastMs = millis();
      p.lastRssi = radio.getRSSI();
      receivePacket(p.name, p.freq, p.bw, p.sf, &p - presets);
      if (pend.active || p.pkts > 0) {  // traffic here: keep listening on this preset
        dwelling = true;
        dwellStart = millis();
        dwellUntil = millis() + DWELL_EXTEND_MS;
        radio.startReceive();
      }
      return;
    }
    serviceIO();
    delay(2);
  }
  radio.standby();
}

int mostActive() {
  int best = -1;
  uint32_t bestN = 0;
  for (int i = 0; i < NPRESET; i++) {
    if (presets[i].pkts > bestN && millis() - presets[i].lastMs < 30UL * 60 * 1000) best = i, bestN = presets[i].pkts;
  }
  return best;
}

// doMesh: scan all presets by CAD; stay on a preset while it carries
// traffic. Every packet heard extends the stay (DWELL_EXTEND_MS), so a busy,
// strong preset keeps the radio; DWELL_MAX_MS caps an unbroken stay so the
// other presets are still checked (3 s scan), and a pending relay always
// holds the radio on its preset until it is sent or cancelled.
void doMesh() {
  uint32_t now = millis();
  if (pend.active) {  // stay put: we may need to hear another relay of it (cancel) or send it
    Preset& p = presets[pend.preset];
    if (curPreset != pend.preset || !dwelling) {
      applyLoRa(p.freq, p.bw, p.sf, p.cr);
      curPreset = pend.preset;
      dwelling = true;
      dwellStart = now;
      loFlag = false;
      radio.startReceive();
    }
    if (loFlag) {
      loFlag = false;
      p.pkts++;
      p.lastMs = now;
      p.lastRssi = radio.getRSSI();
      receivePacket(p.name, p.freq, p.bw, p.sf, pend.preset);
      radio.startReceive();
    }
    relayService();
    dwellUntil = max(dwellUntil, (uint32_t)(millis() + 2000));
    return;
  }
  if (dwelling) {
    if (now > dwellUntil || now - dwellStart > DWELL_MAX_MS) {
      dwelling = false;
      scanUntil = now + 3000;
      radio.standby();
    } else {
      if (loFlag) {
        Preset& p = presets[curPreset];
        loFlag = false;
        p.pkts++;
        p.lastMs = millis();
        p.lastRssi = radio.getRSSI();
        receivePacket(p.name, p.freq, p.bw, p.sf, curPreset);
        dwellUntil = millis() + DWELL_EXTEND_MS;  // good signal: don't hop
        radio.startReceive();
      }
      return;
    }
  }
  int act = mostActive();
  if (act >= 0 && now > scanUntil) {
    dwelling = true;
    dwellStart = now;
    dwellUntil = now + DWELL_EXTEND_MS;
    curPreset = act;
    Preset& p = presets[act];
    applyLoRa(p.freq, p.bw, p.sf, p.cr);
    loFlag = false;
    radio.startReceive();
    return;
  }
  int i = scanIdx++ % NPRESET;
  Preset& p = presets[i];
  curPreset = i;
  if (!applyLoRa(p.freq, p.bw, p.sf, p.cr)) return;
  if (radio.scanChannel() == RADIOLIB_LORA_DETECTED) {
    p.cads++;
    out("{\"t\":\"cad\",\"preset\":\"" + String(p.name) + "\",\"freq\":" + fmtF(p.freq, 4) + "}");
    listenFor(p);
  }
}

// doProbe: one CAD per call, walking the SF x BW matrix.
void doProbe() {
  static int k = 0;
  int si = (k / 3) % 6, bi = k % 3;
  k++;
  if (!applyLoRa(prFreq, PR_BW[bi], PR_SF[si], 5)) return;
  prTries[si][bi]++;
  if (radio.scanChannel() == RADIOLIB_LORA_DETECTED) prHits[si][bi]++;
  if (millis() - prLastOut > 5000) {
    prLastOut = millis();
    String js = "{\"t\":\"probe\",\"freq\":" + fmtF(prFreq, 4) + ",\"hits\":[";
    bool first = true;
    for (int a = 0; a < 6; a++)
      for (int b = 0; b < 3; b++) {
        if (!first) js += ",";
        first = false;
        js += "{\"sf\":" + String(PR_SF[a]) + ",\"bw\":" + fmtF(PR_BW[b], 0) + ",\"hits\":" + prHits[a][b] + ",\"tries\":" + prTries[a][b] + "}";
      }
    out(js + "]}");
  }
}

void doMeter() {
  float r = radio.getRSSI(false);
  mtNow = mtNow < -139 ? r : mtNow * 0.6 + r * 0.4;  // light smoothing
  if (r < mtMin || mtMin == 0) mtMin = r;
  if (r > mtMax) mtMax = r;
  static uint32_t lastHist = 0;
  if (millis() - lastHist > 100) {
    lastHist = millis();
    mtHist[mtHead] = mtNow;
    mtHead = (mtHead + 1) % 128;
  }
  if (millis() - mtLastOut > 200) {
    mtLastOut = millis();
    out("{\"t\":\"meter\",\"freq\":" + fmtF(mtFreq, 4) + ",\"bw\":" + fmtF(mtBw, 1) + ",\"rssi\":" + fmtF(mtNow, 1) +
        ",\"min\":" + fmtF(mtMin, 1) + ",\"max\":" + fmtF(mtMax, 1) + "}");
  }
  delay(10);
}

// ---------------------------------------------------------------- display
int yFor(float dbm, int top, int h, float lo = -130, float hi = -50) {
  float v = (dbm - lo) / (hi - lo);
  v = v < 0 ? 0 : v > 1 ? 1 : v;
  return top + h - 1 - (int)(v * (h - 1));
}

void header(const String& left) {
  oled.setFont(u8g2_font_5x7_tf);
  oled.drawStr(0, 6, left.c_str());
  String right = String(bleConnected ? "BT " : "") + (peersLive() ? "P" + String(peersLive()) + " " : "") + String(hostLinked() ? "HOST " : "-- ") + uptime();
  oled.drawStr(128 - oled.getStrWidth(right.c_str()), 6, right.c_str());
  oled.drawHLine(0, 8, 128);
}

void drawSweep() {
  header("SWEEP " + fmtF(swStart, 0) + "-" + fmtF(swStop, 0) + "MHz");
  const int top = 10, h = 40;
  float best = -200;
  int bi = 0;
  for (int x = 0; x < 128; x++) {
    int i = swN > 1 ? (int)((float)x * (swN - 1) / 127.0f + 0.5f) : 0;
    int y = yFor(swRssi[i], top, h);
    oled.drawVLine(x, y, top + h - y);
    oled.drawPixel(x, yFor(swPeak[i], top, h));  // peak hold
    if (swRssi[i] > best) best = swRssi[i], bi = i;
  }
  oled.setFont(u8g2_font_5x7_tf);
  String l = "pk " + fmtF(swStart + bi * swStep, 2) + " " + fmtF(best, 0) + "dBm";
  oled.drawStr(0, 58, l.c_str());
  String r = String(swMs) + "ms #" + swCount;
  oled.drawStr(128 - oled.getStrWidth(r.c_str()), 58, r.c_str());
  oled.drawStr(0, 64, "-130");
  oled.drawStr(110, 64, "-50");
}

void drawLoRa() {
  header("LORA " + fmtF(loFreq, 3));
  oled.setFont(u8g2_font_6x10_tf);
  String a = "Meshtastic SF" + String(loSf) + " " + fmtF(loBw, 0) + "k";
  oled.drawStr(0, 19, a.c_str());
  String b = "pkts " + String(loPkts) + "  crc " + String(loCrcErr);
  oled.drawStr(0, 30, b.c_str());
  if (loPkts == 0) {
    oled.drawStr(0, 44, "listening...");
    return;
  }
  uint32_t ago = (millis() - loLastMs) / 1000;
  String c = "!" + hex8(loLastFrom) + (loLastTo == 0xffffffff ? " >all" : " >" + hex8(loLastTo).substring(4));
  oled.drawStr(0, 41, c.c_str());
  String d = fmtF(loLastRssi, 0) + "dBm " + fmtF(loLastSnr, 1) + "dB " + String(loLastLen) + "B";
  oled.drawStr(0, 52, d.c_str());
  oled.setFont(u8g2_font_5x7_tf);
  String e = "hops " + String(loLastHopStart - loLastHops) + "/" + String(loLastHopStart) + "  " + String(ago) + "s ago";
  oled.drawStr(0, 63, e.c_str());
}

void drawMeter() {
  header("METER " + fmtF(mtFreq, 3) + " " + fmtF(mtBw, 0) + "k");
  oled.setFont(u8g2_font_logisoso20_tf);
  String v = fmtF(mtNow, 1);
  oled.drawStr(0, 32, v.c_str());
  oled.setFont(u8g2_font_6x10_tf);
  oled.drawStr(oled.getUTF8Width(v.c_str()) + 4 > 90 ? 96 : 92, 32, "dBm");
  int w = (int)((mtNow + 130) / 80 * 128);
  w = w < 0 ? 0 : w > 128 ? 128 : w;
  oled.drawFrame(0, 36, 128, 7);
  oled.drawBox(0, 36, w, 7);
  int mx = (int)((mtMax + 130) / 80 * 127);
  if (mx >= 0 && mx < 128) oled.drawVLine(mx, 34, 11);
  for (int x = 0; x < 128; x++) {  // last 12.8 s
    float s = mtHist[(mtHead + x) % 128];
    oled.drawPixel(x, yFor(s, 45, 12));
  }
  oled.setFont(u8g2_font_5x7_tf);
  String m = "min " + fmtF(mtMin, 0) + " max " + fmtF(mtMax, 0);
  oled.drawStr(0, 64, m.c_str());
}

void drawMesh() {
  String h = dwelling && curPreset >= 0 ? String("MESH listen ") + presets[curPreset].abbr : String("MESH scan");
  header(h);
  oled.setFont(u8g2_font_5x7_tf);
  for (int i = 0; i < NPRESET; i++) {  // 3 x 3 grid: preset, packets; * = being checked
    int x = (i % 3) * 43, y = 17 + (i / 3) * 8;
    String c = String(i == curPreset ? "*" : " ") + presets[i].abbr + " " + String(presets[i].pkts);
    oled.drawStr(x, y, c.c_str());
  }
  oled.drawHLine(0, 34, 128);
  if (loPkts == 0) {
    oled.drawStr(0, 44, "no packets yet");
    String c = "CAD hits " + String([] { uint32_t n = 0; for (auto& p : presets) n += p.cads; return n; }());
    oled.drawStr(0, 53, c.c_str());
    oled.drawStr(0, 63, (String(relayOn ? "relay on " : "relay OFF ") + "!" + hex8(myNode)).c_str());
    return;
  }
  String a = "!" + hex8(loLastFrom) + (loLastTo == 0xffffffff ? ">all " : ">" + hex8(loLastTo).substring(4) + " ") + lastPreset.substring(0, 6);
  oled.drawStr(0, 43, a.c_str());
  String b = fmtF(loLastRssi, 0) + "dBm snr " + fmtF(loLastSnr, 1) + " " + String(loLastLen) + "B";
  oled.drawStr(0, 53, b.c_str());
  String c = "rx " + String(loPkts) + " relay " + String(relayed) + "/" + String(relayCanceled) + (pend.active ? " TX.." : "") + " " + String((millis() - loLastMs) / 1000) + "s";
  oled.drawStr(0, 63, c.c_str());
}

void drawProbe() {
  header("PROBE " + fmtF(prFreq, 3));
  oled.setFont(u8g2_font_5x7_tf);
  oled.drawStr(0, 17, "SF   125k  250k  500k");
  for (int a = 0; a < 6; a++) {
    String r = String(PR_SF[a]) + (PR_SF[a] < 10 ? " " : "");
    for (int b = 0; b < 3; b++) {
      char cell[8];
      snprintf(cell, sizeof cell, " %5lu", (unsigned long)prHits[a][b]);
      r += cell;
    }
    oled.drawStr(0, 25 + a * 7, r.c_str());
  }
}

void draw() {
  oled.clearBuffer();
  if (!radioOk) {
    header(String(MODE_NAME[mode]));
    oled.setFont(u8g2_font_6x10_tf);
    oled.drawStr(0, 24, "radio error");
    oled.drawStr(0, 36, radioErr.c_str());
  } else {
    switch (mode) {
      case MODE_SWEEP: drawSweep(); break;
      case MODE_LORA: drawLoRa(); break;
      case MODE_METER: drawMeter(); break;
      case MODE_MESH: drawMesh(); break;
      case MODE_PROBE: drawProbe(); break;
      default: break;
    }
  }
  oled.sendBuffer();
}

// ---------------------------------------------------------------- commands
// mode sweep|lora|meter
// sweep <start MHz> <stop MHz> <step MHz>
// meter <freq MHz> [rx bw kHz]
// lora <freq MHz> [bw kHz] [sf] [cr] [sync hex]
// probe <freq MHz>
// mode sweep|mesh|meter|lora|probe
// ping | status
void status() {
  out(String("{\"t\":\"status\",\"fw\":\"spectranode-lora\",\"ver\":\"") + SN_FW_VERSION + "\",\"board\":\"heltec_wifi_lora_32_V3\",\"radio\":\"SX1262\"" +
      ",\"mode\":\"" + MODE_NAME[mode] + "\",\"ok\":" + (radioOk ? "true" : "false") + ",\"uptime_s\":" + (millis() - bootMs) / 1000 +
      ",\"node\":\"!" + hex8(myNode) + "\",\"ble\":{\"on\":" + (bleOn ? "true" : "false") + ",\"connected\":" + (bleConnected ? "true" : "false") +
      ",\"peers\":" + String(peersLive()) + ",\"peer_packets\":" + String(peerPackets) + "},\"relay\":{\"on\":" + (relayOn ? "true" : "false") + ",\"relayed\":" + relayed + ",\"canceled\":" + relayCanceled +
      ",\"dupes\":" + relayDupes + ",\"dropped\":" + relayDropped + ",\"pending\":" + (pend.active ? "true" : "false") + "}" +
      ",\"sweep\":{\"start\":" + fmtF(swStart, 3) + ",\"stop\":" + fmtF(swStop, 3) + ",\"step\":" + fmtF(swStep, 3) + "}" +
      ",\"meter\":{\"freq\":" + fmtF(mtFreq, 4) + ",\"bw\":" + fmtF(mtBw, 1) + "}" +
      ",\"lora\":{\"freq\":" + fmtF(loFreq, 3) + ",\"bw\":" + fmtF(loBw, 1) + ",\"sf\":" + loSf + ",\"cr\":" + loCr + ",\"sync\":" + loSync +
      ",\"packets\":" + loPkts + ",\"crc_errors\":" + loCrcErr + "},\"presets\":[" + [] {
        String j;
        for (int i = 0; i < NPRESET; i++) {
          Preset& p = presets[i];
          if (i) j += ",";
          j += "{\"name\":\"" + String(p.name) + "\",\"freq\":" + String(p.freq, 4) + ",\"bw\":" + String(p.bw, 1) + ",\"sf\":" + p.sf +
               ",\"cr\":" + p.cr + ",\"packets\":" + p.pkts + ",\"cad\":" + p.cads + "}";
        }
        return j;
      }() + "]}");
}

// ---------------------------------------------------------------- Bluetooth
// Every SpectraNode node advertises a status beacon and scans for others, so
// nodes see each other; a LoRa packet one node hears is announced in a
// short advert so nearby nodes learn of it too (connectionless). The Nordic
// UART service (the UUIDs BeaconFix nodes use) lets a phone, BeaconFix or
// another node connect, send any serial command and read the JSON stream.
//
// Manufacturer data (company 0xFFFF, "SN", version 1):
//   type 1 status : node u32, mode u8, uptime_min u16, rx u16, relayed u16
//   type 2 packet : node u32 (heard by), from u32, id u32, preset u8,
//                   rssi i8, snr*4 i8, hop_limit u8
#define NUS_SVC "6E400001-B5A3-F393-E0A9-E50E24DCCA9E"
#define NUS_RX "6E400002-B5A3-F393-E0A9-E50E24DCCA9E"
#define NUS_TX "6E400003-B5A3-F393-E0A9-E50E24DCCA9E"

struct Peer {
  uint32_t node;
  int rssi;
  uint8_t mode;
  uint16_t uptimeMin, rx, relayed;
  uint32_t lastMs;
};
static const int PEER_N = 16;
Peer peers[PEER_N];
int peerCount = 0;
uint32_t peerPackets = 0;
bool bleOn = true, bleConnected = false;
NimBLECharacteristic* nusTx = nullptr;
NimBLEAdvertising* bleAdv = nullptr;
portMUX_TYPE bleMux = portMUX_INITIALIZER_UNLOCKED;
String bleCmd;          // command written over NUS, run in loop()
String bleEvents;       // peer events from the scan task, printed in loop()
struct PktAd {
  uint32_t from, id;
  uint8_t preset, hop;
  int8_t rssi, snr4;
  uint8_t sends;
};
PktAd pktAds[4];
int pktAdHead = 0;

void bleSend(const String& s) {
  if (!bleConnected || !nusTx || s.startsWith("{\"t\":\"sweep\"")) return;  // sweeps are too big for BLE
  String line = s + "\n";
  for (size_t i = 0; i < line.length(); i += 180) {
    String part = line.substring(i, min(line.length(), i + 180));
    nusTx->setValue((const uint8_t*)part.c_str(), part.length());
    nusTx->notify();
  }
}

class NusServerCB : public NimBLEServerCallbacks {
  void onConnect(NimBLEServer* srv, NimBLEConnInfo& ci) override {
    bleConnected = true;
    // The peer scan shares the radio with the link; a weak link loses
    // connection events to it. And ask for a 6 s supervision timeout
    // (units of 10 ms) instead of the central's default 420 ms, so a few
    // missed events at the edge of range don't drop the link.
    NimBLEDevice::getScan()->stop();
    srv->updateConnParams(ci.getConnHandle(), 24, 40, 0, 600);
  }
  void onDisconnect(NimBLEServer*, NimBLEConnInfo&, int) override {
    bleConnected = false;
    NimBLEDevice::startAdvertising();
    NimBLEDevice::getScan()->start(0, false, true);
  }
};

class NusRxCB : public NimBLECharacteristicCallbacks {
  void onWrite(NimBLECharacteristic* c, NimBLEConnInfo&) override {
    std::string v = c->getValue();
    portENTER_CRITICAL(&bleMux);
    if (bleCmd.length() < 200) bleCmd += String(v.c_str());
    portEXIT_CRITICAL(&bleMux);
  }
};

Peer* peerFor(uint32_t node) {
  for (int i = 0; i < peerCount; i++)
    if (peers[i].node == node) return &peers[i];
  if (peerCount < PEER_N) {
    peers[peerCount] = {node};
    return &peers[peerCount++];
  }
  int old = 0;  // full: replace the stalest
  for (int i = 1; i < PEER_N; i++)
    if (peers[i].lastMs < peers[old].lastMs) old = i;
  peers[old] = {node};
  return &peers[old];
}

uint32_t rd32(const uint8_t* p) { return p[0] | p[1] << 8 | p[2] << 16 | (uint32_t)p[3] << 24; }
uint16_t rd16(const uint8_t* p) { return p[0] | p[1] << 8; }

class PeerScanCB : public NimBLEScanCallbacks {
  void onResult(const NimBLEAdvertisedDevice* d) override {
    if (!d->haveManufacturerData()) return;
    std::string m = d->getManufacturerData();
    const uint8_t* b = (const uint8_t*)m.data();
    if (m.size() < 10 || b[0] != 0xFF || b[1] != 0xFF || b[2] != 'S' || b[3] != 'N' || b[4] != 1) return;
    uint32_t node = rd32(b + 6);
    if (node == myNode) return;
    String ev;
    portENTER_CRITICAL(&bleMux);
    if (b[5] == 1 && m.size() >= 17) {
      Peer* p = peerFor(node);
      bool fresh = p->lastMs == 0 || millis() - p->lastMs > 60000;
      p->rssi = d->getRSSI(), p->mode = b[10], p->uptimeMin = rd16(b + 11), p->rx = rd16(b + 13), p->relayed = rd16(b + 15);
      p->lastMs = millis();
      if (fresh) ev = "{\"t\":\"peer\",\"node\":\"!" + hex8(node) + "\",\"rssi\":" + String(p->rssi) + ",\"mode\":\"" +
                      String(p->mode < MODE_COUNT ? MODE_NAME[p->mode] : "?") + "\",\"rx\":" + String(p->rx) + ",\"relayed\":" + String(p->relayed) + "}";
    } else if (b[5] == 2 && m.size() >= 23) {
      uint32_t from = rd32(b + 10), id = rd32(b + 14);
      if (findSeen(from, id) < 0) {  // something our own radio did not hear
        peerPackets++;
        ev = "{\"t\":\"peer_packet\",\"via\":\"!" + hex8(node) + "\",\"via_rssi\":" + String(d->getRSSI()) + ",\"from\":\"" + hex8(from) +
             "\",\"id\":\"" + hex8(id) + "\",\"preset\":\"" + String(b[18] < NPRESET ? presets[b[18]].name : "custom") +
             "\",\"rssi\":" + String((int8_t)b[19]) + ",\"snr\":" + String((int8_t)b[20] / 4.0f, 1) + ",\"hop_limit\":" + String(b[21]) + "}";
      }
    }
    if (ev.length() && bleEvents.length() < 1500) bleEvents += ev + "\n";
    portEXIT_CRITICAL(&bleMux);
  }
};

void bleAdvert() {
  if (!bleAdv) return;
  uint8_t m[24] = {0xFF, 0xFF, 'S', 'N', 1};
  size_t n;
  PktAd* pa = nullptr;
  for (auto& x : pktAds)
    if (x.sends) pa = &x;
  if (pa && (millis() / 1000) % 2) {  // alternate packet adverts with status
    m[5] = 2;
    memcpy(m + 6, &myNode, 4);
    memcpy(m + 10, &pa->from, 4);
    memcpy(m + 14, &pa->id, 4);
    m[18] = pa->preset, m[19] = (uint8_t)pa->rssi, m[20] = (uint8_t)pa->snr4, m[21] = pa->hop;
    n = 22;
    pa->sends--;
  } else {
    m[5] = 1;
    memcpy(m + 6, &myNode, 4);
    m[10] = (uint8_t)mode;
    uint16_t up = (millis() - bootMs) / 60000, rx = loPkts, rl = relayed;
    memcpy(m + 11, &up, 2);
    memcpy(m + 13, &rx, 2);
    memcpy(m + 15, &rl, 2);
    n = 17;
  }
  NimBLEAdvertisementData ad;
  ad.setFlags(0x06);
  ad.setManufacturerData(std::string((const char*)m, n));
  NimBLEAdvertisementData sr;
  sr.setName(("SN-" + hex8(myNode)).c_str());
  sr.setCompleteServices(NimBLEUUID(NUS_SVC));
  // Update the data in place. Stopping and restarting every refresh (as
  // this used to) can drop a central's connect request that lands in the
  // gap.
  bleAdv->setAdvertisementData(ad);
  bleAdv->setScanResponseData(sr);
  if (!bleAdv->isAdvertising()) bleAdv->start();
}

void bleAnnouncePacket(uint32_t from, uint32_t id, int preset, float rssi, float snr, uint8_t hop) {
  pktAds[pktAdHead] = {from, id, (uint8_t)(preset < 0 ? 255 : preset), hop, (int8_t)constrain(rssi, -127, 0), (int8_t)constrain(snr * 4, -127, 127), 3};
  pktAdHead = (pktAdHead + 1) % 4;
}

void bleSetup() {
  NimBLEDevice::init(("SN-" + hex8(myNode)).c_str());
  NimBLEDevice::setPower(9);  // +9 dBm: the most every ESP32 variant does; the old +3 left links at the edge
  NimBLEServer* srv = NimBLEDevice::createServer();
  srv->setCallbacks(new NusServerCB());
  NimBLEService* svc = srv->createService(NUS_SVC);
  nusTx = svc->createCharacteristic(NUS_TX, NIMBLE_PROPERTY::NOTIFY);
  NimBLECharacteristic* rx = svc->createCharacteristic(NUS_RX, NIMBLE_PROPERTY::WRITE | NIMBLE_PROPERTY::WRITE_NR);
  rx->setCallbacks(new NusRxCB());
  svc->start();
  bleAdv = NimBLEDevice::getAdvertising();
  bleAdvert();
  NimBLEScan* sc = NimBLEDevice::getScan();
  sc->setScanCallbacks(new PeerScanCB(), true);
  sc->setActiveScan(false);
  sc->setInterval(160);
  sc->setWindow(48);  // ~30% duty: leaves the radio to advertising and the NUS link
  sc->start(0, false, true);
}

// bleService runs from loop(): adverts, queued commands and peer events.
void handleCommand(String line);
void bleService() {
  if (!bleOn) return;
  static uint32_t lastAd = 0;
  // Refresh the status advert every 2 s, every 10 s while a central is
  // connected (it gets status over NUS anyway). This also restarts
  // advertising if anything stopped it.
  if (millis() - lastAd > (bleConnected ? 10000u : 2000u)) {
    lastAd = millis();
    bleAdvert();
  }
  String cmd, ev;
  portENTER_CRITICAL(&bleMux);
  cmd = bleCmd, ev = bleEvents;
  bleCmd = "", bleEvents = "";
  portEXIT_CRITICAL(&bleMux);
  int nl;
  while ((nl = cmd.indexOf('\n')) >= 0) {
    String l = cmd.substring(0, nl);
    cmd = cmd.substring(nl + 1);
    l.trim();
    if (l.length()) handleCommand(l);
  }
  if (cmd.length()) handleCommand(cmd);  // a write without a newline is one command
  while ((nl = ev.indexOf('\n')) >= 0) {
    out(ev.substring(0, nl));
    ev = ev.substring(nl + 1);
  }
}

int peersLive() {
  int n = 0;
  for (int i = 0; i < peerCount; i++)
    if (millis() - peers[i].lastMs < 120000) n++;
  return n;
}

// ---------------------------------------------------------------- Wi-Fi networks
// Up to WIFI_N saved networks (NVS "sn": w0s/w0p ... ). OTA joins the
// strongest one in range.
static const int WIFI_N = 5;

void wifiList() {
  Preferences pr;
  pr.begin("sn", true);
  String js = "{\"t\":\"wifi\",\"networks\":[";
  bool first = true;
  for (int i = 0; i < WIFI_N; i++) {
    String ss = pr.getString(("w" + String(i) + "s").c_str(), "");
    if (!ss.length()) continue;
    ss.replace("\\", "\\\\");
    ss.replace("\"", "\\\"");
    js += String(first ? "" : ",") + "\"" + ss + "\"";
    first = false;
  }
  pr.end();
  out(js + "]}");  // passwords never leave the board
}

void wifiAdd(const String& ssid, const String& pass) {
  Preferences pr;
  pr.begin("sn", false);
  int slot = -1;
  for (int i = 0; i < WIFI_N; i++) {  // same SSID: replace its password
    if (pr.getString(("w" + String(i) + "s").c_str(), "") == ssid) slot = i;
  }
  for (int i = 0; slot < 0 && i < WIFI_N; i++) {
    if (!pr.getString(("w" + String(i) + "s").c_str(), "").length()) slot = i;
  }
  if (slot < 0) slot = WIFI_N - 1;  // full: the last one makes room
  pr.putString(("w" + String(slot) + "s").c_str(), ssid);
  pr.putString(("w" + String(slot) + "p").c_str(), pass);
  pr.end();
}

void wifiDel(String ssid) {
  ssid.trim();
  Preferences pr;
  pr.begin("sn", false);
  for (int i = 0; i < WIFI_N; i++) {
    if (pr.getString(("w" + String(i) + "s").c_str(), "") == ssid) {
      pr.remove(("w" + String(i) + "s").c_str());
      pr.remove(("w" + String(i) + "p").c_str());
    }
  }
  pr.end();
}

// doOTA fetches a new firmware over Wi-Fi and reboots into it (the ESP32
// keeps two app slots, so a failed download leaves this one running).
String otaMsg;
int otaPct = -1;
void drawOTA() {
  oled.clearBuffer();
  oled.setFont(u8g2_font_6x10_tf);
  oled.drawStr(0, 12, "FIRMWARE UPDATE");
  oled.drawStr(0, 28, otaMsg.c_str());
  if (otaPct >= 0) {
    oled.drawFrame(0, 40, 128, 10);
    oled.drawBox(0, 40, otaPct * 128 / 100, 10);
  }
  oled.sendBuffer();
}

void doOTA(const String& url) {
  WiFiMulti multi;
  int nets = 0;
  {
    Preferences pr;
    pr.begin("sn", true);
    for (int i = 0; i < WIFI_N; i++) {
      String ss = pr.getString(("w" + String(i) + "s").c_str(), "");
      if (ss.length()) {
        multi.addAP(ss.c_str(), pr.getString(("w" + String(i) + "p").c_str(), "").c_str());
        nets++;
      }
    }
    String old = pr.getString("ssid", "");  // v1.2.0 single network
    if (old.length()) {
      multi.addAP(old.c_str(), pr.getString("pass", "").c_str());
      nets++;
    }
    pr.end();
  }
  if (!nets) {
    out("{\"t\":\"ota\",\"state\":\"error\",\"error\":\"no wifi saved: wifi add <ssid>|<password>\"}");
    return;
  }
  radio.standby();
  if (bleOn) NimBLEDevice::getScan()->stop();
  otaMsg = "joining wifi";
  otaPct = -1;
  drawOTA();
  WiFi.mode(WIFI_STA);
  uint32_t t0 = millis();
  while (multi.run(5000) != WL_CONNECTED && millis() - t0 < 25000) delay(100);
  if (WiFi.status() == WL_CONNECTED) {
    otaMsg = "wifi " + WiFi.SSID();
    drawOTA();
  }
  if (WiFi.status() != WL_CONNECTED) {
    out("{\"t\":\"ota\",\"state\":\"error\",\"error\":\"wifi did not connect\"}");
    WiFi.mode(WIFI_OFF);
    enterMode(mode);
    return;
  }
  out("{\"t\":\"ota\",\"state\":\"downloading\",\"url\":\"" + url + "\"}");
  otaMsg = "downloading";
  httpUpdate.onProgress([](int cur, int total) {
    int pct = total > 0 ? cur * 100 / total : 0;
    if (pct != otaPct) {
      otaPct = pct;
      drawOTA();
      if (pct % 10 == 0) Serial.printf("{\"t\":\"ota\",\"state\":\"progress\",\"pct\":%d}\n", pct);
    }
  });
  httpUpdate.rebootOnUpdate(true);
  WiFiClient client;
  t_httpUpdate_return r = httpUpdate.update(client, url);
  // Only reached when the update did not happen.
  out("{\"t\":\"ota\",\"state\":\"error\",\"error\":\"" + httpUpdate.getLastErrorString() + "\",\"code\":" + String((int)r) + "}");
  WiFi.mode(WIFI_OFF);
  enterMode(mode);
}

void handleCommand(String line) {
  line.trim();
  lastHostMs = millis();
  if (!line.length()) return;
  char cmd[16] = {0};
  float a = 0, b = 0, c = 0, d = 0;
  unsigned e = 0;
  int n = sscanf(line.c_str(), "%15s %f %f %f %f %x", cmd, &a, &b, &c, &d, &e);
  String k = cmd;
  if (k == "ping") {
    out("{\"t\":\"pong\"}");
  } else if (k == "status") {
    status();
  } else if (k == "mode") {
    String m = line.substring(5);
    m.trim();
    m.toLowerCase();
    if (m == "sweep") enterMode(MODE_SWEEP);
    else if (m == "mesh") enterMode(MODE_MESH);
    else if (m == "lora") enterMode(MODE_LORA);
    else if (m == "meter") enterMode(MODE_METER);
    else if (m == "probe") enterMode(MODE_PROBE);
    else out("{\"t\":\"error\",\"error\":\"mode sweep|mesh|meter|lora|probe\"}");
  } else if (k == "sweep" && n >= 4 && a >= 150 && b <= 960 && b > a && c >= 0.01) {
    swStart = a, swStop = b, swStep = c;
    enterMode(MODE_SWEEP);
  } else if (k == "meter" && n >= 2 && a >= 150 && a <= 960) {
    mtFreq = a;
    if (n >= 3 && b > 4) mtBw = b;
    enterMode(MODE_METER);
  } else if (k == "peers") {
    String js = "{\"t\":\"peers\",\"peers\":[";
    for (int i = 0; i < peerCount; i++) {
      Peer& p = peers[i];
      js += String(i ? "," : "") + "{\"node\":\"!" + hex8(p.node) + "\",\"rssi\":" + String(p.rssi) + ",\"mode\":\"" +
            String(p.mode < MODE_COUNT ? MODE_NAME[p.mode] : "?") + "\",\"uptime_min\":" + String(p.uptimeMin) + ",\"rx\":" + String(p.rx) +
            ",\"relayed\":" + String(p.relayed) + ",\"age_s\":" + String((millis() - p.lastMs) / 1000) + "}";
    }
    out(js + "],\"peer_packets\":" + String(peerPackets) + "}");
  } else if (k == "ble") {
    String v = line.substring(4);
    v.trim();
    Preferences pr;
    pr.begin("sn", false);
    pr.putBool("ble", v != "off");
    pr.end();
    out("{\"t\":\"ble\",\"on\":" + String(v != "off" ? "true" : "false") + ",\"note\":\"takes effect after a restart\"}");
  } else if (k == "relay") {
    String v = line.substring(5);
    v.trim();
    relayOn = v != "off";
    Preferences pr;
    pr.begin("sn", false);
    pr.putBool("relay", relayOn);
    pr.end();
    status();
  } else if (k == "wifi") {
    // wifi add <ssid>|<password> · wifi del <ssid> · wifi list · wifi <ssid>|<password> (= add)
    String v = line.substring(5);
    v.trim();
    if (v.startsWith("add ")) v = v.substring(4);
    if (v == "list") {
      wifiList();
    } else if (v.startsWith("del ")) {
      wifiDel(v.substring(4));
      wifiList();
    } else {
      int bar = v.indexOf('|');
      if (bar < 1) {
        out("{\"t\":\"error\",\"error\":\"wifi add <ssid>|<password>, wifi del <ssid>, wifi list\"}");
        return;
      }
      wifiAdd(v.substring(0, bar), v.substring(bar + 1));
      wifiList();
    }
  } else if (k == "ota") {  // ota <http url of firmware.bin>
    String url = line.substring(4);
    url.trim();
    doOTA(url);
  } else if (k == "probe" && n >= 2 && a >= 150 && a <= 960) {
    prFreq = a;
    enterMode(MODE_PROBE);
  } else if (k == "lora" && n >= 2 && a >= 150 && a <= 960) {
    loFreq = a;
    if (n >= 3 && b > 0) loBw = b;
    if (n >= 4 && c >= 5 && c <= 12) loSf = (uint8_t)c;
    if (n >= 5 && d >= 5 && d <= 8) loCr = (uint8_t)d;
    if (n >= 6) loSync = (uint8_t)e;
    enterMode(MODE_LORA);
  } else {
    out("{\"t\":\"error\",\"error\":\"unknown command\",\"line\":\"" + line + "\"}");
  }
}

// ---------------------------------------------------------------- main
void setup() {
  bootMs = millis();
  Serial.begin(115200);
  pinMode(PIN_VEXT, OUTPUT);
  digitalWrite(PIN_VEXT, LOW);  // power the OLED
  delay(50);
  pinMode(PIN_LED, OUTPUT);
  pinMode(PIN_BTN, INPUT_PULLUP);
  oled.begin();
  oled.clearBuffer();
  oled.setFont(u8g2_font_7x13B_tf);
  oled.drawStr(0, 14, "SpectraNode");
  oled.setFont(u8g2_font_6x10_tf);
  oled.drawStr(0, 30, "LoRa node " SN_FW_VERSION);
  oled.drawStr(0, 44, "SX1262 receive only");
  oled.drawStr(0, 58, "PRG: sweep/mesh/meter");
  oled.sendBuffer();
  SPI.begin(PIN_SCK, PIN_MISO, PIN_MOSI, PIN_NSS);
  // Our Meshtastic node number, as NodeDB derives it: the last 4 MAC bytes.
  uint8_t mac[6];
  esp_read_mac(mac, ESP_MAC_WIFI_STA);
  myNode = ((uint32_t)mac[2] << 24) | ((uint32_t)mac[3] << 16) | ((uint32_t)mac[4] << 8) | mac[5];
  myByte = (myNode & 0xFF) ? (myNode & 0xFF) : 0xFF;
  randomSeed(esp_random());
  {
    Preferences pr;
    pr.begin("sn", true);
    relayOn = pr.getBool("relay", true);
    bleOn = pr.getBool("ble", true);
    pr.end();
  }
  if (bleOn) bleSetup();
  delay(800);
  out(String("{\"t\":\"hello\",\"fw\":\"spectranode-lora\",\"ver\":\"") + SN_FW_VERSION + "\",\"board\":\"heltec_wifi_lora_32_V3\",\"radio\":\"SX1262\",\"node\":\"!" + hex8(myNode) + "\"}");
  enterMode(MODE_MESH);
}

// serviceIO handles serial commands, the button and the screen; it is also
// called while waiting for a packet so the node stays responsive.
void serviceIO() {
  bleService();
  static String line;
  while (Serial.available()) {
    char ch = Serial.read();
    if (ch == '\n' || ch == '\r') {
      if (line.length()) handleCommand(line);
      line = "";
    } else if (line.length() < 120) {
      line += ch;
    }
  }
  static bool btnWas = true;
  static uint32_t btnMs = 0;
  bool btn = digitalRead(PIN_BTN);
  if (!btn && btnWas && millis() - btnMs > 250) {
    btnMs = millis();
    enterMode((Mode)(((int)mode + 1) % BUTTON_MODES));
  }
  btnWas = btn;
  static uint32_t lastDraw = 0;
  if (millis() - lastDraw > 150) {
    lastDraw = millis();
    if (millis() - loLastMs > 80) digitalWrite(PIN_LED, LOW);
    draw();
  }
}

void loop() {
  serviceIO();
  if (!radioOk) {
    delay(20);
    return;
  }
  switch (mode) {
    case MODE_SWEEP: doSweep(); break;
    case MODE_MESH: doMesh(); break;
    case MODE_LORA: doLoRa(); delay(5); break;
    case MODE_METER: doMeter(); break;
    case MODE_PROBE: doProbe(); break;
    default: break;
  }
}
