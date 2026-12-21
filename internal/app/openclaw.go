package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type openClawController struct {
	containerName  string
	socketPath     string
	hostMetricsURL string
	client         *http.Client
	httpClient     *http.Client
}

type openClawStatus struct {
	Enabled          bool      `json:"enabled"`
	Container        string    `json:"container"`
	Exists           bool      `json:"exists"`
	Running          bool      `json:"running"`
	Status           string    `json:"status"`
	Health           string    `json:"health,omitempty"`
	Image            string    `json:"image,omitempty"`
	StartedAt        time.Time `json:"startedAt,omitempty"`
	FinishedAt       time.Time `json:"finishedAt,omitempty"`
	RestartCount     int       `json:"restartCount,omitempty"`
	MetricsSource    string    `json:"metricsSource,omitempty"`
	CPUPercent       float64   `json:"cpuPercent,omitempty"`
	MemoryUsageBytes uint64    `json:"memoryUsageBytes,omitempty"`
	MemoryLimitBytes uint64    `json:"memoryLimitBytes,omitempty"`
	MemoryPercent    float64   `json:"memoryPercent,omitempty"`
	MemoryPressure   string    `json:"memoryPressure,omitempty"`
	CheckedAt        time.Time `json:"checkedAt"`
	Error            string    `json:"error,omitempty"`
}

func newOpenClawController(containerName, socketPath, hostMetricsURL string) *openClawController {
	containerName = strings.TrimSpace(containerName)
	if containerName == "" {
		return nil
	}
	if strings.TrimSpace(socketPath) == "" {
		socketPath = "/var/run/docker.sock"
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableCompression: true,
	}
	return &openClawController{
		containerName:  containerName,
		socketPath:     socketPath,
		hostMetricsURL: strings.TrimSpace(hostMetricsURL),
		client: &http.Client{
			Transport: transport,
			Timeout:   25 * time.Second,
		},
		httpClient: &http.Client{
			Timeout: 3 * time.Second,
		},
	}
}

func (c *openClawController) enabled() bool {
	return c != nil && c.containerName != ""
}

func (c *openClawController) inspect(ctx context.Context) (openClawStatus, error) {
	result := openClawStatus{
		Enabled:   true,
		Container: c.containerName,
		CheckedAt: time.Now().UTC(),
	}

	inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	endpoint := "http://docker/containers/" + url.PathEscape(c.containerName) + "/json"
	req, err := http.NewRequestWithContext(inspectCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return result, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return result, fmt.Errorf("无法连接 Docker 服务: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		result.Exists = false
		result.Status = "not_found"
		return result, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return result, fmt.Errorf("Docker 返回状态 %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var raw struct {
		RestartCount int `json:"RestartCount"`
		Config       struct {
			Image string `json:"Image"`
		} `json:"Config"`
		State struct {
			Status     string    `json:"Status"`
			Running    bool      `json:"Running"`
			StartedAt  time.Time `json:"StartedAt"`
			FinishedAt time.Time `json:"FinishedAt"`
			Health     *struct {
				Status string `json:"Status"`
			} `json:"Health"`
		} `json:"State"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&raw); err != nil {
		return result, fmt.Errorf("解析容器信息失败: %w", err)
	}

	result.Exists = true
	result.Running = raw.State.Running
	result.Status = raw.State.Status
	result.Image = raw.Config.Image
	result.RestartCount = raw.RestartCount
	if raw.State.StartedAt.Year() > 1 {
		result.StartedAt = raw.State.StartedAt.UTC()
	}
	if raw.State.FinishedAt.Year() > 1 {
		result.FinishedAt = raw.State.FinishedAt.UTC()
	}
	if raw.State.Health != nil {
		result.Health = raw.State.Health.Status
	}

	if c.hostMetricsURL != "" {
		if hostMetrics, hostErr := c.fetchHostMetrics(ctx); hostErr == nil {
			result.MetricsSource = "host"
			result.CPUPercent = hostMetrics.cpuPercent
			result.MemoryUsageBytes = hostMetrics.memoryUsedBytes
			result.MemoryLimitBytes = hostMetrics.memoryTotalBytes
			result.MemoryPercent = hostMetrics.memoryPercent
			result.MemoryPressure = hostMetrics.memoryPressure
			return result, nil
		}
	}

	if result.Running {
		if cpu, memUsage, memLimit, statsErr := c.fetchStats(ctx); statsErr == nil {
			result.MetricsSource = "container"
			result.CPUPercent = cpu
			result.MemoryUsageBytes = memUsage
			result.MemoryLimitBytes = memLimit
		}
	}
	return result, nil
}

type hostMetricsSnapshot struct {
	cpuPercent       float64
	memoryUsedBytes  uint64
	memoryTotalBytes uint64
	memoryPercent    float64
	memoryPressure   string
}

func (c *openClawController) fetchHostMetrics(ctx context.Context) (hostMetricsSnapshot, error) {
	metricsCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	parsed, err := url.Parse(c.hostMetricsURL)
	if err != nil {
		return hostMetricsSnapshot{}, err
	}
	req, err := http.NewRequestWithContext(metricsCtx, http.MethodGet, c.hostMetricsURL, nil)
	if err != nil {
		return hostMetricsSnapshot{}, err
	}
	if strings.EqualFold(parsed.Hostname(), "host.docker.internal") {
		port := parsed.Port()
		if port != "" {
			req.Host = "127.0.0.1:" + port
		} else {
			req.Host = "127.0.0.1"
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return hostMetricsSnapshot{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return hostMetricsSnapshot{}, fmt.Errorf("host metrics status %d", resp.StatusCode)
	}

	var payload struct {
		System *struct {
			CPU *struct {
				Percent *float64 `json:"percent"`
			} `json:"cpu"`
			Memory *struct {
				UsedBytes  uint64   `json:"used_bytes"`
				TotalBytes uint64   `json:"total_bytes"`
				Percent    *float64 `json:"percent"`
				Pressure   string   `json:"pressure"`
			} `json:"memory"`
		} `json:"system"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&payload); err != nil {
		return hostMetricsSnapshot{}, err
	}
	if payload.System == nil || payload.System.Memory == nil || payload.System.Memory.TotalBytes == 0 {
		return hostMetricsSnapshot{}, errors.New("host metrics incomplete")
	}

	snapshot := hostMetricsSnapshot{
		memoryUsedBytes:  payload.System.Memory.UsedBytes,
		memoryTotalBytes: payload.System.Memory.TotalBytes,
		memoryPressure:   payload.System.Memory.Pressure,
	}
	if payload.System.CPU != nil && payload.System.CPU.Percent != nil {
		snapshot.cpuPercent = *payload.System.CPU.Percent
	}
	if payload.System.Memory.Percent != nil {
		snapshot.memoryPercent = *payload.System.Memory.Percent
	} else {
		snapshot.memoryPercent = math.Round(float64(snapshot.memoryUsedBytes)/float64(snapshot.memoryTotalBytes)*1000) / 10
	}
	return snapshot, nil
}

func (c *openClawController) fetchStats(ctx context.Context) (float64, uint64, uint64, error) {
	statsCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	endpoint := "http://docker/containers/" + url.PathEscape(c.containerName) + "/stats?stream=false&one-shot=true"
	req, err := http.NewRequestWithContext(statsCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, 0, 0, fmt.Errorf("stats status %d", resp.StatusCode)
	}

	var stats struct {
		CPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
			OnlineCPUs     uint64 `json:"online_cpus"`
		} `json:"cpu_stats"`
		PreCPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
		} `json:"precpu_stats"`
		MemoryStats struct {
			Usage uint64            `json:"usage"`
			Limit uint64            `json:"limit"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&stats); err != nil {
		return 0, 0, 0, err
	}

	var cpuPercent float64
	if stats.CPUStats.CPUUsage.TotalUsage > stats.PreCPUStats.CPUUsage.TotalUsage &&
		stats.CPUStats.SystemCPUUsage > stats.PreCPUStats.SystemCPUUsage {
		cpuDelta := float64(stats.CPUStats.CPUUsage.TotalUsage - stats.PreCPUStats.CPUUsage.TotalUsage)
		systemDelta := float64(stats.CPUStats.SystemCPUUsage - stats.PreCPUStats.SystemCPUUsage)
		cpus := float64(stats.CPUStats.OnlineCPUs)
		if cpus < 1 {
			cpus = 1
		}
		cpuPercent = math.Round((cpuDelta/systemDelta)*cpus*1000) / 10
	}

	memUsage := stats.MemoryStats.Usage
	if inactiveFile := stats.MemoryStats.Stats["inactive_file"]; inactiveFile > 0 && memUsage > inactiveFile {
		memUsage -= inactiveFile
	} else if cache := stats.MemoryStats.Stats["cache"]; cache > 0 && memUsage > cache {
		memUsage -= cache
	}
	return cpuPercent, memUsage, stats.MemoryStats.Limit, nil
}

func (c *openClawController) runAction(ctx context.Context, action string) error {
	var pathSuffix string
	switch action {
	case "restart":
		pathSuffix = "/restart?t=10"
	case "start":
		pathSuffix = "/start"
	case "stop":
		pathSuffix = "/stop?t=10"
	default:
		return errors.New("不支持的操作类型")
	}

	actionCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	endpoint := "http://docker/containers/" + url.PathEscape(c.containerName) + pathSuffix
	req, err := http.NewRequestWithContext(actionCtx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("无法连接 Docker 服务: %w", err)
	}
	defer resp.Body.Close()

	// Docker returns 204 No Content on success and 304 Not Modified if already started/stopped.
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		return nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return errors.New("未找到指定的小龙虾容器")
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("容器操作失败 (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
}

func (s *Server) requireOpenClawAccess(w http.ResponseWriter, r *http.Request) (authPrincipal, bool) {
	principal, ok := principalFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
		return authPrincipal{}, false
	}
	if !principal.canManageOpenClaw() {
		writeError(w, http.StatusForbidden, errors.New("没有小龙虾容器控制权限"))
		return authPrincipal{}, false
	}
	return principal, true
}

func (s *Server) handleOpenClawStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOpenClawAccess(w, r); !ok {
		return
	}
	if !s.openclaw.enabled() {
		writeJSON(w, http.StatusOK, openClawStatus{
			Enabled:   false,
			CheckedAt: time.Now().UTC(),
		})
		return
	}
	status, err := s.openclaw.inspect(r.Context())
	if err != nil {
		status.Error = err.Error()
		writeJSON(w, http.StatusOK, status)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleOpenClawAction(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOpenClawAccess(w, r); !ok {
		return
	}
	if !s.openclaw.enabled() {
		writeError(w, http.StatusNotFound, errors.New("未配置小龙虾容器控制"))
		return
	}
	var request struct {
		Action string `json:"action"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("操作请求格式错误"))
		return
	}
	action := strings.ToLower(strings.TrimSpace(request.Action))
	if err := s.openclaw.runAction(r.Context(), action); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	status, err := s.openclaw.inspect(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, openClawStatus{
			Enabled:   true,
			Container: s.openclaw.containerName,
			CheckedAt: time.Now().UTC(),
			Error:     err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, status)
}
