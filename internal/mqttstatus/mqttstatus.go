package mqttstatus

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/health"
	"github.com/garethgeorge/backrest/internal/oplog"
	"go.uber.org/zap"
)

type Service struct {
	config *config.ConfigManager
	oplog  *oplog.OpLog

	mu     sync.Mutex
	client *client
}

func New(config *config.ConfigManager, oplog *oplog.OpLog) *Service {
	return &Service{config: config, oplog: oplog}
}

func (s *Service) Run(ctx context.Context) {
	trigger := make(chan struct{}, 1)
	notify := func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}

	configCh := s.config.OnChange.Subscribe()
	defer s.config.OnChange.Unsubscribe(configCh)

	opSub := oplog.Subscription(func([]*v1.Operation, oplog.OperationEvent) { notify() })
	s.oplog.Subscribe(oplog.Query{}, &opSub)
	defer s.oplog.Unsubscribe(&opSub)

	notify()
	retryTicker := time.NewTicker(30 * time.Second)
	defer retryTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.close()
			return
		case <-configCh:
			notify()
		case <-retryTicker.C:
			notify()
		case <-trigger:
			s.sync(ctx)
		}
	}
}

func (s *Service) sync(ctx context.Context) {
	cfg, err := s.config.Get()
	if err != nil {
		zap.L().Warn("mqtt status: get config", zap.Error(err))
		return
	}
	mqttCfg := cfg.GetHomeAssistantMqtt()
	if mqttCfg == nil || !mqttCfg.GetEnabled() {
		s.close()
		return
	}

	c := s.ensureClient(ctx, mqttCfg, cfg.GetInstance())
	if c == nil {
		return
	}
	if err := publishSnapshot(c, cfg, s.oplog); err != nil {
		zap.L().Warn("mqtt status: publish snapshot", zap.Error(err))
		s.close()
	}
}

func (s *Service) ensureClient(ctx context.Context, mqttCfg *v1.HomeAssistantMqtt, instance string) *client {
	s.mu.Lock()
	defer s.mu.Unlock()
	clientKey := mqttConfigKey(mqttCfg)
	if s.client != nil && s.client.configKey == clientKey {
		return s.client
	}
	if s.client != nil {
		_ = s.client.Publish(s.client.availabilityTopic, []byte("offline"), 0, true)
		s.client.Close()
		s.client = nil
	}

	c, err := connect(mqttCfg, fmt.Sprintf("backrest-%s", sanitizeID(instance)))
	if err != nil {
		zap.L().Warn("mqtt status: connect", zap.Error(err))
		return nil
	}
	s.client = c
	go func() {
		for {
			topic, payload, err := c.ReadPublish()
			if err != nil {
				if ctx.Err() == nil {
					zap.L().Warn("mqtt status: read", zap.Error(err))
				}
				s.closeClient(c)
				return
			}
			if topic == defaultDiscoveryPrefix(mqttCfg)+"/status" && strings.EqualFold(string(payload), "online") {
				s.sync(ctx)
			}
		}
	}()
	return c
}

func mqttConfigKey(cfg *v1.HomeAssistantMqtt) string {
	return strings.Join([]string{
		cfg.GetBrokerUrl(),
		cfg.GetUsername(),
		cfg.GetPassword(),
		defaultDiscoveryPrefix(cfg),
		defaultTopicPrefix(cfg),
	}, "\x00")
}

func (s *Service) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		_ = s.client.Publish(s.client.availabilityTopic, []byte("offline"), 0, true)
		s.client.Close()
		s.client = nil
	}
}

func (s *Service) closeClient(c *client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == c {
		s.client.Close()
		s.client = nil
	}
}

func publishSnapshot(c *client, cfg *v1.Config, log *oplog.OpLog) error {
	mqttCfg := cfg.GetHomeAssistantMqtt()
	retain := mqttCfg.GetRetain()
	qos := byte(mqttCfg.GetQos())
	discoveryPrefix := defaultDiscoveryPrefix(mqttCfg)
	topicPrefix := strings.Trim(defaultTopicPrefix(mqttCfg), "/")
	deviceID := sanitizeID(cfg.GetInstance())
	if deviceID == "" {
		deviceID = "backrest"
	}

	report := health.Evaluate(cfg, log, time.Now())
	planStatuses := make(map[string]string)
	repoStatuses := make(map[string]string)
	for _, resource := range report.Resources {
		if resource.PlanID != "" {
			planStatuses[resource.PlanID] = resource.Status
		}
		if resource.RepoID != "" {
			repoStatuses[resource.RepoID] = worseStatus(repoStatuses[resource.RepoID], resource.Status)
		}
	}
	if err := publishEntity(c, discoveryPrefix, topicPrefix, deviceID, "instance", cfg.GetInstance(), "Backrest", report.Status, map[string]any{"resources": report.Resources}, qos, retain); err != nil {
		return err
	}
	repoDisabled := make(map[string]bool, len(cfg.GetRepos()))
	for _, repo := range cfg.GetRepos() {
		repoDisabled[repo.GetId()] = repo.GetDisabled()
		status := repoStatuses[repo.GetId()]
		if status == "" {
			status = "ok"
		}
		if repo.GetDisabled() {
			status = "disabled"
		}
		if err := publishEntity(c, discoveryPrefix, topicPrefix, deviceID, "repo", repo.GetId(), "Repo "+repo.GetId(), status, map[string]any{"repoId": repo.GetId(), "disabled": repo.GetDisabled()}, qos, retain); err != nil {
			return err
		}
	}
	for _, plan := range cfg.GetPlans() {
		status := planStatuses[plan.GetId()]
		if status == "" {
			status = "ok"
		}
		if plan.GetDisabled() || repoDisabled[plan.GetRepo()] {
			status = "disabled"
		}
		if err := publishEntity(c, discoveryPrefix, topicPrefix, deviceID, "plan", plan.GetId(), "Plan "+plan.GetId(), status, map[string]any{"planId": plan.GetId(), "repoId": plan.GetRepo(), "disabled": plan.GetDisabled() || repoDisabled[plan.GetRepo()]}, qos, retain); err != nil {
			return err
		}
	}

	instanceMetrics := backupMetrics{}
	for _, plan := range cfg.GetPlans() {
		metrics, err := collectBackupMetrics(log, cfg.GetInstance(), plan.GetId(), time.Now())
		if err != nil {
			return fmt.Errorf("collect metrics for plan %q: %w", plan.GetId(), err)
		}
		instanceMetrics.add(metrics)
		if err := publishPlanMetrics(c, discoveryPrefix, topicPrefix, deviceID, plan.GetId(), metrics, qos, retain); err != nil {
			return err
		}
	}
	return publishInstanceMetrics(c, discoveryPrefix, topicPrefix, deviceID, instanceMetrics, qos, retain)
}

func publishPlanMetrics(c *client, discoveryPrefix, topicPrefix, deviceID, planID string, metrics backupMetrics, qos byte, retain bool) error {
	for metric, value := range latestMetricValues(metrics) {
		metadata := metricMetadata(metric)
		if err := publishMetric(c, discoveryPrefix, topicPrefix, deviceID, "plan", planID, "Plan "+planID+" "+metadata.Name, metric, value, metadata, qos, retain); err != nil {
			return err
		}
	}
	for metric, value := range rollingMetricValues(metrics) {
		metadata := metricMetadata(metric)
		if err := publishMetric(c, discoveryPrefix, topicPrefix, deviceID, "plan", planID, "Plan "+planID+" "+metadata.Name, metric, value, metadata, qos, retain); err != nil {
			return err
		}
	}
	return nil
}

func publishInstanceMetrics(c *client, discoveryPrefix, topicPrefix, deviceID string, metrics backupMetrics, qos byte, retain bool) error {
	for metric, value := range rollingMetricValues(metrics) {
		metadata := metricMetadata(metric)
		if err := publishMetric(c, discoveryPrefix, topicPrefix, deviceID, "instance", deviceID, "Backrest "+metadata.Name, metric, value, metadata, qos, retain); err != nil {
			return err
		}
	}
	return nil
}

func worseStatus(current, candidate string) string {
	rank := map[string]int{"": 0, "ok": 1, "pending": 2, "running": 3, "warning": 4, "unhealthy": 5}
	if rank[candidate] > rank[current] {
		return candidate
	}
	return current
}

func publishEntity(c *client, discoveryPrefix, topicPrefix, deviceID, typ, id, name, state string, attrs map[string]any, qos byte, retain bool) error {
	entityID := sanitizeID(typ + "_" + id)
	stateTopic := fmt.Sprintf("%s/%s/%s/state", topicPrefix, typ, entityID)
	attrTopic := fmt.Sprintf("%s/%s/%s/attributes", topicPrefix, typ, entityID)
	configTopic := fmt.Sprintf("%s/sensor/%s/%s/config", discoveryPrefix, deviceID, entityID)
	discovery := map[string]any{
		"name":                  name,
		"unique_id":             deviceID + "_" + entityID,
		"state_topic":           stateTopic,
		"json_attributes_topic": attrTopic,
		"availability_topic":    topicPrefix + "/availability",
		"payload_available":     "online",
		"payload_not_available": "offline",
		"icon":                  "mdi:backup-restore",
		"device": map[string]any{
			"identifiers":  []string{deviceID},
			"name":         "Backrest",
			"manufacturer": "Backrest",
		},
	}
	configBytes, _ := json.Marshal(discovery)
	attrBytes, _ := json.Marshal(attrs)
	if err := c.Publish(configTopic, configBytes, qos, true); err != nil {
		return err
	}
	if err := c.Publish(attrTopic, attrBytes, qos, retain); err != nil {
		return err
	}
	return c.Publish(stateTopic, []byte(state), qos, retain)
}

type metricMeta struct {
	Name        string
	Unit        string
	DeviceClass string
	StateClass  string
}

func metricMetadata(metric string) metricMeta {
	switch metric {
	case "last_backup_completed":
		return metricMeta{Name: "Last backup completed", DeviceClass: "timestamp"}
	case "last_backup_duration_seconds":
		return metricMeta{Name: "Last backup duration", Unit: "s", DeviceClass: "duration", StateClass: "measurement"}
	case "last_backup_bytes_scanned":
		return metricMeta{Name: "Last backup bytes scanned", Unit: "B", DeviceClass: "data_size", StateClass: "measurement"}
	case "last_backup_bytes_added":
		return metricMeta{Name: "Last backup bytes added", Unit: "B", DeviceClass: "data_size", StateClass: "measurement"}
	case "last_backup_file_warnings":
		return metricMeta{Name: "Last backup file warnings"}
	case "bytes_scanned_30d":
		return metricMeta{Name: "Bytes scanned (30 days)", Unit: "B", DeviceClass: "data_size", StateClass: "measurement"}
	case "bytes_added_30d":
		return metricMeta{Name: "Bytes added (30 days)", Unit: "B", DeviceClass: "data_size", StateClass: "measurement"}
	case "backups_success_30d":
		return metricMeta{Name: "Successful backups (30 days)", StateClass: "measurement"}
	case "backups_warning_30d":
		return metricMeta{Name: "Warning backups (30 days)", StateClass: "measurement"}
	case "backups_failed_30d":
		return metricMeta{Name: "Failed backups (30 days)", StateClass: "measurement"}
	default:
		return metricMeta{Name: metric}
	}
}

func publishMetric(c *client, discoveryPrefix, topicPrefix, deviceID, typ, id, name, metric, value string, meta metricMeta, qos byte, retain bool) error {
	resourceID := sanitizeID(id)
	metricID := sanitizeID(typ + "_" + id + "_" + metric)
	stateTopic := fmt.Sprintf("%s/%s/%s/metrics/%s/state", topicPrefix, typ, resourceID, metric)
	configTopic := fmt.Sprintf("%s/sensor/%s/%s/config", discoveryPrefix, deviceID, metricID)
	discovery := metricDiscovery(deviceID, name, stateTopic, topicPrefix, metricID, meta)
	configBytes, _ := json.Marshal(discovery)
	if err := c.Publish(configTopic, configBytes, qos, true); err != nil {
		return err
	}
	return c.Publish(stateTopic, []byte(value), qos, retain)
}

func metricDiscovery(deviceID, name, stateTopic, topicPrefix, metricID string, meta metricMeta) map[string]any {
	discovery := map[string]any{
		"name":                  name,
		"unique_id":             deviceID + "_" + metricID,
		"state_topic":           stateTopic,
		"availability_topic":    topicPrefix + "/availability",
		"payload_available":     "online",
		"payload_not_available": "offline",
		"icon":                  "mdi:chart-line",
		"device": map[string]any{
			"identifiers":  []string{deviceID},
			"name":         "Backrest",
			"manufacturer": "Backrest",
		},
	}
	if meta.Unit != "" {
		discovery["unit_of_measurement"] = meta.Unit
	}
	if meta.DeviceClass != "" {
		discovery["device_class"] = meta.DeviceClass
	}
	if meta.StateClass != "" {
		discovery["state_class"] = meta.StateClass
	}
	return discovery
}

func defaultDiscoveryPrefix(cfg *v1.HomeAssistantMqtt) string {
	if cfg.GetDiscoveryPrefix() != "" {
		return strings.Trim(cfg.GetDiscoveryPrefix(), "/")
	}
	return "homeassistant"
}

func defaultTopicPrefix(cfg *v1.HomeAssistantMqtt) string {
	if cfg.GetTopicPrefix() != "" {
		return cfg.GetTopicPrefix()
	}
	return "backrest"
}

func sanitizeID(in string) string {
	in = strings.ToLower(in)
	var b strings.Builder
	for _, r := range in {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

type client struct {
	conn              net.Conn
	configKey         string
	availabilityTopic string
	mu                sync.Mutex
	packetID          uint16
}

func connect(cfg *v1.HomeAssistantMqtt, clientID string) (*client, error) {
	u, err := url.Parse(cfg.GetBrokerUrl())
	if err != nil {
		return nil, err
	}
	address := u.Host
	if u.Port() == "" {
		address = net.JoinHostPort(u.Hostname(), "1883")
	}
	conn, err := net.DialTimeout("tcp", address, 10*time.Second)
	if err != nil {
		return nil, err
	}
	c := &client{conn: conn, configKey: mqttConfigKey(cfg), availabilityTopic: strings.Trim(defaultTopicPrefix(cfg), "/") + "/availability", packetID: 1}
	if err := c.connect(clientID, cfg.GetUsername(), cfg.GetPassword()); err != nil {
		conn.Close()
		return nil, err
	}
	if err := c.Subscribe(defaultDiscoveryPrefix(cfg) + "/status"); err != nil {
		conn.Close()
		return nil, err
	}
	if err := c.Publish(c.availabilityTopic, []byte("online"), 0, true); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *client) connect(clientID, username, password string) error {
	var payload []byte
	payload = appendString(payload, clientID)
	payload = appendString(payload, c.availabilityTopic)
	payload = appendString(payload, "offline")
	var flags byte = 0x26
	if username != "" {
		flags |= 0x80
	}
	if password != "" {
		flags |= 0x40
	}
	var vh []byte
	vh = appendString(vh, "MQTT")
	vh = append(vh, 4, flags, 0, 30)
	if username != "" {
		payload = appendString(payload, username)
	}
	if password != "" {
		payload = appendString(payload, password)
	}
	if err := c.writePacket(0x10, append(vh, payload...)); err != nil {
		return err
	}
	header := make([]byte, 4)
	if _, err := io.ReadFull(c.conn, header); err != nil {
		return err
	}
	if header[0] != 0x20 || header[3] != 0 {
		return fmt.Errorf("mqtt connack failed: %v", header)
	}
	return nil
}

func (c *client) Publish(topic string, payload []byte, qos byte, retain bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A single reader handles broker traffic and HA birth messages. Publishing
	// at QoS 0 avoids competing reads for PUBACK packets on the same stream.
	qos = 0
	var body []byte
	body = appendString(body, topic)
	body = append(body, payload...)
	header := byte(0x30 | (qos << 1))
	if retain {
		header |= 0x01
	}
	return c.writePacket(header, body)
}

func (c *client) Subscribe(topic string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	packetID := c.nextPacketID()
	var body []byte
	body = binary.BigEndian.AppendUint16(body, packetID)
	body = appendString(body, topic)
	body = append(body, 0)
	if err := c.writePacket(0x82, body); err != nil {
		return err
	}
	header := make([]byte, 5)
	if _, err := io.ReadFull(c.conn, header); err != nil {
		return err
	}
	if header[0] != 0x90 {
		return fmt.Errorf("mqtt subscribe ack failed: %v", header)
	}
	return nil
}

func (c *client) ReadPublish() (string, []byte, error) {
	for {
		if err := c.conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
			return "", nil, err
		}
		packetType, body, err := c.readPacket()
		if err != nil {
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				c.mu.Lock()
				pingErr := c.writePacket(0xc0, nil)
				c.mu.Unlock()
				if pingErr == nil {
					continue
				}
				return "", nil, pingErr
			}
			return "", nil, err
		}
		switch packetType & 0xf0 {
		case 0x30:
			if len(body) < 2 {
				return "", nil, fmt.Errorf("short publish packet")
			}
			topicLen := int(binary.BigEndian.Uint16(body[:2]))
			if len(body) < 2+topicLen {
				return "", nil, fmt.Errorf("short publish topic")
			}
			return string(body[2 : 2+topicLen]), body[2+topicLen:], nil
		case 0xd0:
			continue
		}
	}
}

func (c *client) Close() {
	c.conn.Close()
}

func (c *client) nextPacketID() uint16 {
	c.packetID++
	if c.packetID == 0 {
		c.packetID = 1
	}
	return c.packetID
}

func (c *client) writePacket(packetType byte, body []byte) error {
	packet := []byte{packetType}
	packet = append(packet, encodeRemainingLength(len(body))...)
	packet = append(packet, body...)
	_, err := c.conn.Write(packet)
	return err
}

func (c *client) readPacket() (byte, []byte, error) {
	first := make([]byte, 1)
	if _, err := io.ReadFull(c.conn, first); err != nil {
		return 0, nil, err
	}
	length, err := readRemainingLength(c.conn)
	if err != nil {
		return 0, nil, err
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(c.conn, body); err != nil {
		return 0, nil, err
	}
	return first[0], body, nil
}

func appendString(out []byte, s string) []byte {
	out = binary.BigEndian.AppendUint16(out, uint16(len(s)))
	return append(out, []byte(s)...)
}

func encodeRemainingLength(length int) []byte {
	var out []byte
	for {
		encoded := byte(length % 128)
		length /= 128
		if length > 0 {
			encoded |= 128
		}
		out = append(out, encoded)
		if length == 0 {
			return out
		}
	}
}

func readRemainingLength(r io.Reader) (int, error) {
	multiplier := 1
	value := 0
	for i := 0; i < 4; i++ {
		var b [1]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		value += int(b[0]&127) * multiplier
		if b[0]&128 == 0 {
			return value, nil
		}
		multiplier *= 128
	}
	return 0, fmt.Errorf("malformed remaining length")
}
