package weixin

import (
	"regexp"
	"strconv"
	"strings"
)

// DefaultChannelVersion is the npm plugin version used as the protocol baseline.
const DefaultChannelVersion = "2.4.10"

func buildCommonHeaders(routeTag, channelVersion string) map[string]string {
	// iLink encodes the major, minor and patch numbers as 0x00MMNNPP.
	version := clientVersion(channelVersion)
	if version == 0 {
		version = clientVersion(DefaultChannelVersion)
	}
	headers := map[string]string{
		"iLink-App-Id":            "bot",
		"iLink-App-ClientVersion": strconv.Itoa(version),
	}
	if routeTag != "" {
		headers["SKRouteTag"] = routeTag
	}
	return headers
}

func clientVersion(version string) int {
	core, _, _ := strings.Cut(version, "-")
	core, _, _ = strings.Cut(core, "+")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return 0
	}
	var value int
	for _, part := range parts {
		n, err := strconv.ParseUint(part, 10, 8)
		if err != nil {
			return 0
		}
		value = value<<8 | int(n)
	}
	return value
}

var (
	agentProduct = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,32}/[a-zA-Z0-9_.+-]{1,32}$`)
	agentComment = regexp.MustCompile(`^\([\x20-\x27\x2a-\x7e]{1,64}\)$`)
)

// Keep complete name/version products and their optional ASCII comments.
func sanitizeBotAgent(raw string) string {
	fields := strings.Fields(raw)
	var out strings.Builder
	for i := 0; i < len(fields); i++ {
		product := fields[i]
		if strings.HasPrefix(product, "(") {
			for i+1 < len(fields) && !strings.HasSuffix(fields[i], ")") {
				i++
			}
			continue
		}
		if !agentProduct.MatchString(product) {
			continue
		}
		if i+1 < len(fields) && strings.HasPrefix(fields[i+1], "(") {
			i++
			start := i
			for i+1 < len(fields) && !strings.HasSuffix(fields[i], ")") {
				i++
			}
			if comment := strings.Join(fields[start:i+1], " "); agentComment.MatchString(comment) {
				product += " " + comment
			}
		}
		if out.Len() > 0 {
			product = " " + product
		}
		if out.Len()+len(product) > 256 {
			break
		}
		out.WriteString(product)
	}
	if out.Len() == 0 {
		return "OpenClaw"
	}
	return out.String()
}
