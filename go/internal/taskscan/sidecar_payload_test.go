package taskscan

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestSidecarPayloadIsPassedOnStdinNotArgv(t *testing.T) {
	payload := `{"network":{"proxy_server":"http://user:proxy-pass-7731@proxy.local:8080"},"engines":[{"api_key":"sk-translate-9911"}]}`
	for name, script := range map[string]string{"copy": copySidecarScript, "actor": actorSidecarScript} {
		cmd := sidecarCommand(context.Background(), "python", script, payload, []string{"PATH=/bin"})
		for _, arg := range cmd.Args {
			if strings.Contains(arg, "proxy-pass-7731") || strings.Contains(arg, "sk-translate-9911") {
				t.Fatalf("%s sidecar payload leaked into argv: %v", name, cmd.Args)
			}
		}
		if cmd.Args[len(cmd.Args)-1] == payload {
			t.Fatalf("%s sidecar payload is the last argv entry", name)
		}
		raw, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			t.Fatalf("%s sidecar stdin: %v", name, err)
		}
		if string(raw) != payload {
			t.Fatalf("%s sidecar stdin = %q, want payload", name, raw)
		}
		if !strings.Contains(script, "sys.stdin.buffer.read()") || strings.Contains(script, "sys.argv[-1]") {
			t.Fatalf("%s sidecar script must read the request from stdin", name)
		}
	}
}
