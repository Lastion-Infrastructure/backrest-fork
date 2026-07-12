package config

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestValidateHomeAssistantMqtt(t *testing.T) {
	tests := []struct {
		name    string
		config  *v1.HomeAssistantMqtt
		wantErr bool
	}{
		{name: "disabled accepts empty config", config: &v1.HomeAssistantMqtt{}},
		{
			name: "valid tcp broker",
			config: &v1.HomeAssistantMqtt{
				Enabled:   true,
				BrokerUrl: "tcp://mqtt.example:1883",
			},
		},
		{
			name:    "missing broker",
			config:  &v1.HomeAssistantMqtt{Enabled: true},
			wantErr: true,
		},
		{
			name: "unsupported scheme",
			config: &v1.HomeAssistantMqtt{
				Enabled:   true,
				BrokerUrl: "https://mqtt.example",
			},
			wantErr: true,
		},
		{
			name: "unsupported qos",
			config: &v1.HomeAssistantMqtt{
				Enabled:   true,
				BrokerUrl: "tcp://mqtt.example:1883",
				Qos:       1,
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateHomeAssistantMqtt(tc.config)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateHomeAssistantMqtt() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateAdvancedHealth(t *testing.T) {
	if err := validateAdvancedHealth(&v1.AdvancedHealth{}); err != nil {
		t.Fatalf("disabled config should be accepted: %v", err)
	}
	if err := validateAdvancedHealth(&v1.AdvancedHealth{Enabled: true}); err == nil {
		t.Fatal("enabled config without token should fail")
	}
	if err := validateAdvancedHealth(&v1.AdvancedHealth{Enabled: true, Token: "secret"}); err != nil {
		t.Fatalf("enabled config with token should be accepted: %v", err)
	}
	if err := validateAdvancedHealth(&v1.AdvancedHealth{Enabled: true, Token: "secret", OverdueGraceSeconds: -1}); err == nil {
		t.Fatal("negative grace should fail")
	}
}

func TestIntegrationSecretsRoundTrip(t *testing.T) {
	full := &v1.Config{
		HomeAssistantMqtt: &v1.HomeAssistantMqtt{Password: "mqtt-secret"},
		AdvancedHealth:    &v1.AdvancedHealth{Token: "health-secret"},
	}
	sanitized := SanitizeForNetwork(full)
	if sanitized.GetHomeAssistantMqtt().GetPassword() != "********" {
		t.Fatal("MQTT password was not sanitized")
	}
	if sanitized.GetAdvancedHealth().GetToken() != "********" {
		t.Fatal("health token was not sanitized")
	}
	rehydrated := RehydrateNetworkSanitizedConfig(sanitized, full)
	if rehydrated.GetHomeAssistantMqtt().GetPassword() != "mqtt-secret" {
		t.Fatal("MQTT password was not rehydrated")
	}
	if rehydrated.GetAdvancedHealth().GetToken() != "health-secret" {
		t.Fatal("health token was not rehydrated")
	}
}
