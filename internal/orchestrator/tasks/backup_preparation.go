package tasks

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
)

const (
	defaultPreparationTimeout = 5 * time.Minute
	preparationCleanupTimeout = 30 * time.Second
	maxPreparationErrorBody   = 4096
)

var preparationPollInterval = 2 * time.Second

type backupPreparation struct {
	config *v1.HttpBackupPreparation
	client *http.Client
	vars   any
}

func newBackupPreparation(config *v1.HttpBackupPreparation, vars any) *backupPreparation {
	return &backupPreparation{config: config, client: http.DefaultClient, vars: vars}
}

func (p *backupPreparation) prepare(ctx context.Context) error {
	timeout := defaultPreparationTimeout
	if seconds := p.config.GetReadinessTimeoutSeconds(); seconds > 0 {
		timeout = time.Duration(seconds) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	status, err := p.execute(ctx, p.config.GetStart())
	if err != nil {
		return fmt.Errorf("start request: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("start request returned HTTP %d", status)
	}
	if p.config.GetMode() != v1.HttpBackupPreparation_MODE_POLL {
		return nil
	}

	ticker := time.NewTicker(preparationPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for readiness: %w", ctx.Err())
		case <-ticker.C:
			status, err = p.execute(ctx, p.config.GetPoll())
			if err != nil {
				return fmt.Errorf("poll request: %w", err)
			}
			switch status {
			case http.StatusOK:
				return nil
			case http.StatusAccepted:
				continue
			default:
				return fmt.Errorf("poll request returned HTTP %d", status)
			}
		}
	}
}

func (p *backupPreparation) cleanup() error {
	if p.config.GetEnd().GetUrl() == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), preparationCleanupTimeout)
	defer cancel()
	status, err := p.execute(ctx, p.config.GetEnd())
	if err != nil {
		return fmt.Errorf("end request: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("end request returned HTTP %d", status)
	}
	return nil
}

func (p *backupPreparation) execute(ctx context.Context, config *v1.HttpBackupPreparation_Request) (int, error) {
	body, err := hookutil.RenderTemplate(config.GetBodyTemplate(), p.vars)
	if err != nil {
		return 0, fmt.Errorf("render body template: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, preparationMethod(config.GetMethod()), config.GetUrl(), strings.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("create request: %w", err)
	}
	for key, value := range config.GetHeaders() {
		req.Header.Set(key, value)
	}
	if body != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(io.LimitReader(response.Body, maxPreparationErrorBody))
		if body := strings.TrimSpace(string(responseBody)); body != "" {
			return response.StatusCode, fmt.Errorf("HTTP %d: %s", response.StatusCode, body)
		}
	}
	return response.StatusCode, nil
}

func preparationMethod(method v1.HttpBackupPreparation_Method) string {
	switch method {
	case v1.HttpBackupPreparation_METHOD_GET:
		return http.MethodGet
	case v1.HttpBackupPreparation_METHOD_PUT:
		return http.MethodPut
	case v1.HttpBackupPreparation_METHOD_PATCH:
		return http.MethodPatch
	default:
		return http.MethodPost
	}
}
