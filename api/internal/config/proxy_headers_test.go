package config

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	nginxComment     = regexp.MustCompile(`(?m)(^|\s)#.*$`)
	proxySetHeader   = regexp.MustCompile(`(?m)^\s*proxy_set_header\s+(\S+)\s`)
	proxyPassesToAPI = regexp.MustCompile(`proxy_pass\s+(http://taillight_api|\$api_backend)`)
)

// splitLocations returns the server-level text of an nginx config and the body
// of each location block, comments stripped. Locations here hold no nested
// blocks.
func splitLocations(conf string) (server string, locations []string) {
	conf = nginxComment.ReplaceAllString(conf, "")
	for {
		start := strings.Index(conf, "location ")
		if start < 0 {
			return server + conf, locations
		}
		end := start + strings.Index(conf[start:], "\n    }")
		server += conf[:start]
		locations = append(locations, conf[start:end])
		conf = conf[end:]
	}
}

func headersSet(conf string) []string {
	matches := proxySetHeader.FindAllStringSubmatch(conf, -1)
	names := make([]string, len(matches))
	for i, m := range matches {
		names[i] = m[1]
	}
	return names
}

// TestProxyConfigsOverwriteClientHeaders checks every location that reaches
// the API: a client must not be able to supply the identity headers itself.
// nginx drops the server-level proxy_set_header lines in a location that sets
// any header of its own, so such a location has to repeat them all.
func TestProxyConfigsOverwriteClientHeaders(t *testing.T) {
	identity := []string{"Host", "X-Real-IP", "X-Forwarded-For", "X-Forwarded-Proto", "X-Request-ID"}
	tests := []struct {
		file string
		want []string
	}{
		{"../../../docs/nginx-reverse-proxy.conf.example", append(slices.Clone(identity), "X-Forwarded-Host")},
		{"../../../docs/nginx-reverse-proxy-docker.conf", append(slices.Clone(identity), "X-Forwarded-Host")},
		{"../../../frontend/nginx.conf", identity},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			data, err := os.ReadFile(tt.file)
			if err != nil {
				t.Fatal(err)
			}
			server, locations := splitLocations(string(data))
			checked := 0
			for _, loc := range locations {
				if !proxyPassesToAPI.MatchString(loc) {
					continue
				}
				checked++
				got := headersSet(loc)
				if len(got) == 0 {
					got = headersSet(server)
				}
				for _, h := range tt.want {
					if !slices.Contains(got, h) {
						t.Errorf("%s does not set %s", strings.TrimSpace(strings.SplitN(loc, "{", 2)[0]), h)
					}
				}
			}
			if checked < 2 {
				t.Errorf("found %d locations that reach the API, want the stream and the rest", checked)
			}
		})
	}
}
