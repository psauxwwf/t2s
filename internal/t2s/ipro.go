package t2s

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"t2s/pkg/shell"
)

func ipRouteShowDefault() (string, error) {
	out, err := shell.New("ip", "ro", "sh", "default").Run()
	if err != nil {
		return "", fmt.Errorf("get default gateway: %w", err)
	}
	lines := strings.Split(out, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return "", fmt.Errorf("get first line of default gateways: empty output")
	}
	return lines[0], nil
}

type gateway struct {
	device  string
	address string
}

func (g gateway) endpointArgs() []string {
	var args []string
	if g.address != "" {
		args = append(args, "via", g.address)
	}
	return append(args, "dev", g.device)
}

type ipro struct {
	route        []string
	metric       int
	metricExists bool
	raised       bool
	defgate      gateway
}

func getIpro(metricDefault int, logger *slog.Logger) (*ipro, error) {
	line, err := ipRouteShowDefault()
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 3 {
		return nil, fmt.Errorf("default gateway line is too short: %q", line)
	}

	metric, metricExists := getMetric(fields, metricDefault, logger)
	defgate, err := getDefaultGateway(fields)
	if err != nil {
		return nil, err
	}
	return &ipro{
		route:        fields,
		metric:       metric,
		metricExists: metricExists,
		defgate:      defgate,
	}, nil
}

func getDefaultGateway(fields []string) (gateway, error) {
	var g gateway
	for i, entry := range fields {
		switch entry {
		case "via":
			if i+1 < len(fields) {
				g.address = fields[i+1]
			}
		case "dev":
			if i+1 < len(fields) {
				g.device = fields[i+1]
			}
		}
	}
	if g.device == "" {
		return g, fmt.Errorf("default gateway device not found in %q", strings.Join(fields, " "))
	}
	return g, nil
}

func getMetric(fields []string, metric int, logger *slog.Logger) (int, bool) {
	for i, entry := range fields {
		if entry != "metric" {
			continue
		}
		if i+1 >= len(fields) {
			return metric, false
		}
		existing, err := strconv.Atoi(fields[i+1])
		if err == nil && metric >= existing {
			adjusted := max(existing/2, 1)
			logger.Warn("metric adjusted", "default_metric", metric, "existing_metric", existing, "set_metric", adjusted)
			return adjusted, true
		}
		return metric, true
	}
	return metric, false
}
