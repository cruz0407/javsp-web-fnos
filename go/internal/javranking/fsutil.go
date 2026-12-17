package javranking

import (
	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/sidecar"
)

// writeJSONFile mirrors storage._write_json: json.dumps(payload,
// ensure_ascii=False, indent=2) written through an atomic temp-file replace.
func writeJSONFile(path string, payload any) error {
	if path == "" {
		return nil
	}
	data, err := pyjson.EncodePretty(payload)
	if err != nil {
		return err
	}
	return sidecar.WriteFileAtomic(path, data, 0o644)
}
