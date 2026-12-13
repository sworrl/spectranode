// Package bus is the thin MQTT layer every SpectraNode service shares.
//
// Topics are namespaced as <prefix>/<service>/..., with a retained
// <prefix>/<service>/status of "online"/"offline" maintained via the
// MQTT last-will so dashboards can see which services are alive.
package bus

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/sworrl/spectranode/internal/env"
)

// Config describes how to reach the broker.
type Config struct {
	URL      string // tcp://mosquitto:1883
	Username string
	Password string
	ClientID string
	Prefix   string // topic root, default "spectranode"
	Service  string // e.g. "iss", "js8"
}

// ConfigFromEnv reads MQTT_URL, MQTT_USERNAME, MQTT_PASSWORD,
// MQTT_CLIENT_ID and MQTT_TOPIC_PREFIX.
func ConfigFromEnv(service string) Config {
	return Config{
		URL:      env.String("MQTT_URL", "tcp://mosquitto:1883"),
		Username: env.String("MQTT_USERNAME", ""),
		Password: env.String("MQTT_PASSWORD", ""),
		ClientID: env.String("MQTT_CLIENT_ID", "spectranode-"+service),
		Prefix:   strings.Trim(env.String("MQTT_TOPIC_PREFIX", "spectranode"), "/"),
		Service:  service,
	}
}

// Bus is a connected MQTT client scoped to one service's topic tree.
type Bus struct {
	cfg    Config
	client mqtt.Client
	log    *slog.Logger
	mu     sync.Mutex
	subs   map[string]mqtt.MessageHandler
}

// Connect dials the broker, retrying until it succeeds. Paho handles
// reconnects after that; subscriptions are re-established on every
// (re)connect.
func Connect(cfg Config, log *slog.Logger) (*Bus, error) {
	b := &Bus{cfg: cfg, log: log, subs: map[string]mqtt.MessageHandler{}}
	status := b.Topic("status")

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.URL).
		SetClientID(cfg.ClientID).
		SetUsername(cfg.Username).
		SetPassword(cfg.Password).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5*time.Second).
		SetMaxReconnectInterval(30*time.Second).
		SetKeepAlive(30*time.Second).
		SetOrderMatters(false).
		SetWill(status, "offline", 1, true).
		SetOnConnectHandler(func(c mqtt.Client) {
			log.Info("mqtt connected", "broker", cfg.URL)
			c.Publish(status, 1, true, "online")
			b.mu.Lock()
			defer b.mu.Unlock()
			for topic, h := range b.subs {
				if t := c.Subscribe(topic, 1, h); t.Wait() && t.Error() != nil {
					log.Error("mqtt resubscribe failed", "topic", topic, "err", t.Error())
				}
			}
		}).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			log.Warn("mqtt connection lost", "err", err)
		})

	b.client = mqtt.NewClient(opts)
	// With ConnectRetry the token completes only once connected, so this
	// blocks until the broker is reachable — what we want at startup.
	if t := b.client.Connect(); t.Wait() && t.Error() != nil {
		return nil, fmt.Errorf("mqtt connect %s: %w", cfg.URL, t.Error())
	}
	return b, nil
}

// Topic joins parts under <prefix>/<service>/.
func (b *Bus) Topic(parts ...string) string {
	return strings.Join(append([]string{b.cfg.Prefix, b.cfg.Service}, parts...), "/")
}

// PublishJSON marshals v and publishes it at QoS 1.
func (b *Bus) PublishJSON(topic string, retained bool, v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal for %s: %w", topic, err)
	}
	return b.Publish(topic, retained, payload)
}

// Publish sends raw bytes at QoS 1. It does not block on the broker ack
// so a slow broker cannot stall an RF ingest loop; failures are logged.
func (b *Bus) Publish(topic string, retained bool, payload []byte) error {
	t := b.client.Publish(topic, 1, retained, payload)
	go func() {
		if t.WaitTimeout(10*time.Second) && t.Error() != nil {
			b.log.Warn("mqtt publish failed", "topic", topic, "err", t.Error())
		}
	}()
	return nil
}

// Subscribe registers h for topic; it survives reconnects.
func (b *Bus) Subscribe(topic string, h func(topic string, payload []byte)) error {
	handler := func(_ mqtt.Client, m mqtt.Message) { h(m.Topic(), m.Payload()) }
	b.mu.Lock()
	b.subs[topic] = handler
	b.mu.Unlock()
	if t := b.client.Subscribe(topic, 1, handler); t.Wait() && t.Error() != nil {
		return fmt.Errorf("subscribe %s: %w", topic, t.Error())
	}
	return nil
}

// Close publishes "offline" and disconnects cleanly.
func (b *Bus) Close() {
	if t := b.client.Publish(b.Topic("status"), 1, true, "offline"); t.WaitTimeout(2 * time.Second) {
		_ = t.Error()
	}
	b.client.Disconnect(1000)
}
