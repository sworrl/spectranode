// sn_esp32_bridge: an ESP32 devkit as an extra sensor for the SpectraNode Pi
// toolkit. Prints one JSON object per line; spectranode-toolkit reads them
// ([esp32] in spectranode.toml) and adds them to the node's sensors topic.
//
//   {"t":"hello","fw":"sn-esp32-bridge 1","chip":"ESP32-D0WD-V3","mac":"..."}
//   {"t":"hb","up_ms":123456,"heap":234567}                 every 10 s
//   {"t":"wifi","n":14,"aps":[{"ssid":"..","bssid":"..","rssi":-61,"ch":6,"enc":"wpa2"}, ...]}   every 60 s
//   {"t":"dht","raw":"028c015fee"}                          every 5 s if DHT_PIN >= 0
//
// The Pi decodes and checksums the AM2302 frame (sntoolkit/dht.py), so this
// sketch only does the bit timing. Real readings only: a failed read prints
// nothing.
//
// Link to the Pi: the devkit's own USB cable is easiest (/dev/ttyUSB0 on the
// Pi, no wiring, and it powers the ESP32). For GPIO: set LINK_UART to 1 and
// wire ESP32 GPIO17 (TX2) -> Pi GPIO15 (RX, pin 10), ESP32 GPIO16 (RX2) <-
// Pi GPIO14 (TX, pin 8), GND to GND. Both are 3.3 V logic.
//
// Board: "ESP32 Dev Module" in the Arduino IDE (esp32 core 2.x or 3.x).

#include <WiFi.h>

#define LINK_UART 0     // 0 = USB serial, 1 = UART2 on GPIO16/17
#define BAUD 115200
#define DHT_PIN -1      // GPIO with an AM2302 data line (10k pull-up to 3.3 V), -1 = none

#if LINK_UART
#define OUT Serial2
#else
#define OUT Serial
#endif

static const char *encName(wifi_auth_mode_t m) {
  switch (m) {
    case WIFI_AUTH_OPEN: return "open";
    case WIFI_AUTH_WEP: return "wep";
    case WIFI_AUTH_WPA_PSK: return "wpa";
    case WIFI_AUTH_WPA2_PSK: return "wpa2";
    case WIFI_AUTH_WPA_WPA2_PSK: return "wpa/wpa2";
    case WIFI_AUTH_WPA2_ENTERPRISE: return "wpa2-eap";
    case WIFI_AUTH_WPA3_PSK: return "wpa3";
    case WIFI_AUTH_WPA2_WPA3_PSK: return "wpa2/wpa3";
    default: return "other";
  }
}

static void printJsonString(const String &s) {
  OUT.print('"');
  for (size_t i = 0; i < s.length(); i++) {
    char c = s[i];
    if (c == '"' || c == '\\') { OUT.print('\\'); OUT.print(c); }
    else if ((uint8_t)c < 0x20) OUT.printf("\\u%04x", c);
    else OUT.print(c);
  }
  OUT.print('"');
}

static void scanWifi() {
  int n = WiFi.scanNetworks(false, true);  // blocking, include hidden
  if (n < 0) return;
  OUT.printf("{\"t\":\"wifi\",\"n\":%d,\"aps\":[", n);
  // scanNetworks returns them strongest first
  for (int i = 0; i < n && i < 10; i++) {
    if (i) OUT.print(',');
    OUT.print("{\"ssid\":");
    printJsonString(WiFi.SSID(i));
    OUT.printf(",\"bssid\":\"%s\",\"rssi\":%d,\"ch\":%d,\"enc\":\"%s\"}",
               WiFi.BSSIDstr(i).c_str(), WiFi.RSSI(i), WiFi.channel(i), encName(WiFi.encryptionType(i)));
  }
  OUT.println("]}");
  WiFi.scanDelete();
}

#if DHT_PIN >= 0
// AM2302 single-wire read (Aosong AM2302 datasheet, section 7): host pulls
// the line low >= 1 ms, sensor answers 80 us low + 80 us high, then 40 bits,
// each 50 us low followed by 26-28 us high (0) or 70 us high (1).
static portMUX_TYPE mux = portMUX_INITIALIZER_UNLOCKED;

static int32_t waitLevel(int level, uint32_t timeout_us) {
  uint32_t t0 = micros();
  while (digitalRead(DHT_PIN) != level)
    if (micros() - t0 > timeout_us) return -1;
  return micros() - t0;
}

static bool readDht(uint8_t b[5]) {
  memset(b, 0, 5);
  pinMode(DHT_PIN, OUTPUT);
  digitalWrite(DHT_PIN, LOW);
  delayMicroseconds(1100);
  portENTER_CRITICAL(&mux);
  pinMode(DHT_PIN, INPUT_PULLUP);
  bool ok = waitLevel(LOW, 100) >= 0 && waitLevel(HIGH, 100) >= 0 && waitLevel(LOW, 100) >= 0;
  for (int i = 0; ok && i < 40; i++) {
    if (waitLevel(HIGH, 80) < 0) { ok = false; break; }
    int32_t high = waitLevel(LOW, 100);
    if (high < 0) { ok = false; break; }
    if (high > 40) b[i / 8] |= 0x80 >> (i % 8);
  }
  portEXIT_CRITICAL(&mux);
  return ok;
}
#endif

void setup() {
#if LINK_UART
  Serial2.begin(BAUD, SERIAL_8N1, 16, 17);
#else
  Serial.begin(BAUD);
#endif
  WiFi.mode(WIFI_STA);
  WiFi.disconnect();
  delay(200);
  OUT.printf("{\"t\":\"hello\",\"fw\":\"sn-esp32-bridge 1\",\"chip\":\"%s\",\"mac\":\"%s\"}\n",
             ESP.getChipModel(), WiFi.macAddress().c_str());
}

void loop() {
  static uint32_t lastHb = 0, lastScan = 0, lastDht = 0;
  uint32_t now = millis();
  if (now - lastHb >= 10000 || lastHb == 0) {
    lastHb = now;
    OUT.printf("{\"t\":\"hb\",\"up_ms\":%lu,\"heap\":%lu}\n", (unsigned long)now, (unsigned long)ESP.getFreeHeap());
  }
  if (now - lastScan >= 60000 || lastScan == 0) {
    lastScan = now;
    scanWifi();
  }
#if DHT_PIN >= 0
  if (now - lastDht >= 5000) {  // the sensor needs >= 2 s between reads
    lastDht = now;
    uint8_t b[5];
    if (readDht(b)) OUT.printf("{\"t\":\"dht\",\"raw\":\"%02x%02x%02x%02x%02x\"}\n", b[0], b[1], b[2], b[3], b[4]);
  }
#endif
  delay(50);
}
