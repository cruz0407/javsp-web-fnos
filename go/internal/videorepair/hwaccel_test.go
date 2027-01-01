package videorepair

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func fakeHWEnv(devices []string, hwaccels, encoderList, vainfo string, vainfoAvailable bool, encodeFail map[string]bool) hwProbeEnv {
	return hwProbeEnv{
		Glob: func(pattern string) ([]string, error) { return devices, nil },
		LookPath: func(file string) (string, error) {
			if file == "vainfo" {
				if vainfoAvailable {
					return "/usr/bin/vainfo", nil
				}
				return "", exec.ErrNotFound
			}
			return file, nil
		},
		Run: func(ctx context.Context, name string, args ...string) (string, string, error) {
			joined := strings.Join(args, " ")
			if name == "vainfo" {
				return vainfo, "", nil
			}
			switch {
			case strings.Contains(joined, "-hwaccels"):
				return hwaccels, "", nil
			case strings.Contains(joined, "-encoders"):
				return encoderList, "", nil
			case strings.Contains(joined, "-c:v h264_vaapi"):
				if encodeFail["h264_vaapi"] {
					return "", "device init failed", &Error{Code: CodeToolWarning, Detail: "试编码失败"}
				}
				return "", "", nil
			case strings.Contains(joined, "-c:v hevc_vaapi"):
				if encodeFail["hevc_vaapi"] {
					return "", "device init failed", &Error{Code: CodeToolWarning, Detail: "试编码失败"}
				}
				return "", "", nil
			}
			return "", "", nil
		},
	}
}

const hd530LikeVainfo = `vainfo: Driver version: Intel iHD driver
vainfo: Supported profile and entrypoints
      VAProfileH264ConstrainedBaseline:	VAEntrypointVLD
      VAProfileH264Main               :	VAEntrypointVLD
      VAProfileH264High               :	VAEntrypointVLD
      VAProfileHEVCMain               :	VAEntrypointVLD
`

const encodersWithVAAPI = `Encoders:
 V..... h264_vaapi           H.264/AVC (VAAPI)
 V..... hevc_vaapi           H.265/HEVC (VAAPI)
 A..... aac                  AAC (Advanced Audio Coding)
`

func TestHardwareDetectionVAAPIMatrix(t *testing.T) {
	policy := DefaultPolicy()
	env := fakeHWEnv([]string{"/dev/dri/renderD128"}, "Hardware acceleration methods:\nvaapi\nvdpau\n",
		encodersWithVAAPI, hd530LikeVainfo, true, nil)
	caps := detectHardwareWith(context.Background(), env, policy)
	if !caps.Decode.Available || caps.Decode.Backend != "vaapi" || caps.Decode.Device != "/dev/dri/renderD128" {
		t.Fatalf("expected VAAPI decode available: %+v", caps.Decode)
	}
	if !caps.Decode.H264 || !caps.Decode.HEVCMain8 {
		t.Fatalf("H.264 and HEVC Main 8-bit should be detected: %+v", caps.Decode)
	}
	if caps.Decode.HEVCMain10 || caps.Decode.AV1 {
		t.Fatalf("HEVC Main10/AV1 must not be claimed: %+v", caps.Decode)
	}
	if !caps.Encode.Available || len(caps.Encode.Backends) != 2 {
		t.Fatalf("expected h264_vaapi/hevc_vaapi encoders: %+v", caps.Encode)
	}
	if caps.Encode.Enabled {
		t.Fatal("hardware encode conversion must never be enabled automatically")
	}
	if choice := decodeChoiceFor(policy, caps); choice.Backend != "vaapi" || choice.Device != "/dev/dri/renderD128" {
		t.Fatalf("decode choice should use vaapi: %+v", choice)
	}
}

func TestHardwareDetectionMG580MatrixNotHardcoded(t *testing.T) {
	// A different profile matrix (e.g. H.264 only, no HEVC) must be reported
	// exactly as detected without inheriting any board assumption.
	vainfo := "VAProfileH264Main : VAEntrypointVLD\nVAProfileH264High : VAEntrypointVLD\nVAProfileAV1Profile0 : VAEntrypointVLD\n"
	env := fakeHWEnv([]string{"/dev/dri/renderD129"}, "vaapi\n", encodersWithVAAPI, vainfo, true, nil)
	caps := detectHardwareWith(context.Background(), env, DefaultPolicy())
	if !caps.Decode.H264 || caps.Decode.HEVCMain8 || !caps.Decode.AV1 {
		t.Fatalf("matrix must follow detected profiles: %+v", caps.Decode)
	}
	if caps.Decode.Device != "/dev/dri/renderD129" {
		t.Fatalf("should use detected device, not hardcoded renderD128: %+v", caps.Decode)
	}
}

func TestHardwareRequiresSameDeviceVLD(t *testing.T) {
	env := fakeHWEnv([]string{"/dev/dri/renderD129"}, "vaapi\n", "", "VAProfileH264High: VAEntrypointEncSlice\nVAProfileHEVCMain10: VAEntrypointEncSliceLP\nVAProfileAV1Profile0: VAEntrypointVLD\n", true, nil)
	got := detectHardwareWith(context.Background(), env, DefaultPolicy()).Decode
	if got.Available || got.H264 || got.HEVCMain10 || !got.AV1 {
		t.Fatalf("encode-only false positive: %+v", got)
	}
	run := env.Run
	env.Run = func(ctx context.Context, name string, args ...string) (string, string, error) {
		if name == "vainfo" {
			if strings.Join(args, " ") != "--display drm --device /dev/dri/renderD129" {
				t.Fatal("must not probe default display")
			}
			return "", "private path", exec.ErrNotFound
		}
		return run(ctx, name, args...)
	}
	got = detectHardwareWith(context.Background(), env, DefaultPolicy()).Decode
	if got.Available || !strings.Contains(got.Reason, "DRM") || strings.Contains(got.Reason, "private") {
		t.Fatalf("bad error: %+v", got)
	}
}

func TestHardwareDetectionFallbacks(t *testing.T) {
	policy := DefaultPolicy()
	cases := []struct {
		name string
		env  hwProbeEnv
		want string
	}{
		{"no-device", fakeHWEnv(nil, "vaapi\n", encodersWithVAAPI, hd530LikeVainfo, true, nil), "未发现 /dev/dri/renderD"},
		{"no-vaapi-hwaccel", fakeHWEnv([]string{"/dev/dri/renderD128"}, "cuda\n", encodersWithVAAPI, hd530LikeVainfo, true, nil), "未报告 vaapi"},
		{"missing-vainfo", fakeHWEnv([]string{"/dev/dri/renderD128"}, "vaapi\n", encodersWithVAAPI, "", false, nil), "vainfo"},
		{"vainfo-no-h264", fakeHWEnv([]string{"/dev/dri/renderD128"}, "vaapi\n", encodersWithVAAPI, "VAProfileHEVCMain : VAEntrypointVLD\n", true, nil), "H.264 VLD"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			caps := detectHardwareWith(context.Background(), c.env, policy)
			if caps.Decode.Available {
				t.Fatalf("must not claim decode available: %+v", caps.Decode)
			}
			choice := decodeChoiceFor(policy, caps)
			if choice.Backend != "cpu" || choice.FallbackReason == "" {
				t.Fatalf("must fall back to CPU with a reason: %+v", choice)
			}
			if !strings.Contains(caps.Decode.Reason+caps.Decode.Note+choice.FallbackReason, c.want) {
				t.Fatalf("reason %q should contain %q", caps.Decode.Reason+caps.Decode.Note+choice.FallbackReason, c.want)
			}
		})
	}
	// Explicit CPU policy disables hardware decode even when available.
	cpuPolicy := DefaultPolicy()
	cpuPolicy.HardwareDecode = "cpu"
	env := fakeHWEnv([]string{"/dev/dri/renderD128"}, "vaapi\n", encodersWithVAAPI, hd530LikeVainfo, true, nil)
	caps := detectHardwareWith(context.Background(), env, cpuPolicy)
	if caps.Decode.Available || caps.Decode.State != CapStateOff {
		t.Fatalf("cpu policy must not use vaapi: %+v", caps.Decode)
	}
}

func TestHardwareEncodeProbeFailureAndClosedMode(t *testing.T) {
	env := fakeHWEnv([]string{"/dev/dri/renderD128"}, "vaapi\n", encodersWithVAAPI, hd530LikeVainfo, true,
		map[string]bool{"h264_vaapi": true, "hevc_vaapi": true})
	caps := detectHardwareWith(context.Background(), env, DefaultPolicy())
	if caps.Encode.Available || caps.Encode.State != CapStateUnsupported {
		t.Fatalf("failed VAAPI encode probe must be reported unavailable: %+v", caps.Encode)
	}
	// Hardware encode conversion remains closed: policy validation rejects it.
	req := "vaapi_hevc"
	p := DefaultPolicy().Apply(SettingsRequest{HardwareEncode: &req, ConfirmHardwareEncode: boolPtr(true)})
	if err := p.Validate(); err == nil || CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("hardware encode mode must be rejected pending independent acceptance, got %v", err)
	}
	capsClosed := detectHardwareWith(context.Background(), fakeHWEnv([]string{"/dev/dri/renderD128"}, "vaapi\n", encodersWithVAAPI, hd530LikeVainfo, true, nil), func() Policy {
		pp := DefaultPolicy()
		pp.HardwareEncode = "vaapi_h264"
		return pp
	}())
	if capsClosed.Encode.Enabled || capsClosed.Encode.State != CapStateUnsupported {
		t.Fatalf("hardware encode must stay closed: %+v", capsClosed.Encode)
	}
}

func boolPtr(v bool) *bool { return &v }
