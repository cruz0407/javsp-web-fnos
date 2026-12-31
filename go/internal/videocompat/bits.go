package videocompat

import "fmt"

// bitReader reads RBSP bits MSB-first. All readers are bounds-checked so a
// truncated or malformed parameter set fails cleanly instead of panicking.
type bitReader struct {
	data []byte
	pos  int // bit position
}

func newBitReader(data []byte) *bitReader { return &bitReader{data: data} }

func (r *bitReader) remaining() int { return len(r.data)*8 - r.pos }

func (r *bitReader) readBit() (uint64, error) {
	if r.pos >= len(r.data)*8 {
		return 0, fmt.Errorf("bitstream exhausted")
	}
	byteIndex := r.pos >> 3
	bitIndex := 7 - (r.pos & 7)
	r.pos++
	return uint64((r.data[byteIndex] >> uint(bitIndex)) & 1), nil
}

func (r *bitReader) readBits(n int) (uint64, error) {
	if n < 0 || n > 64 {
		return 0, fmt.Errorf("invalid bit count %d", n)
	}
	var out uint64
	for i := 0; i < n; i++ {
		bit, err := r.readBit()
		if err != nil {
			return 0, err
		}
		out = (out << 1) | bit
	}
	return out, nil
}

func (r *bitReader) skipBits(n int) error {
	if n < 0 || r.pos+n > len(r.data)*8 {
		return fmt.Errorf("bitstream exhausted")
	}
	r.pos += n
	return nil
}

// readUE reads an unsigned Exp-Golomb code (ue(v)).
func (r *bitReader) readUE() (uint64, error) {
	zeros := 0
	for {
		bit, err := r.readBit()
		if err != nil {
			return 0, err
		}
		if bit == 1 {
			break
		}
		zeros++
		if zeros > 31 {
			return 0, fmt.Errorf("exp-golomb overflow")
		}
	}
	if zeros == 0 {
		return 0, nil
	}
	suffix, err := r.readBits(zeros)
	if err != nil {
		return 0, err
	}
	return (1 << uint(zeros)) - 1 + suffix, nil
}

// readSE reads a signed Exp-Golomb code (se(v)).
func (r *bitReader) readSE() (int64, error) {
	value, err := r.readUE()
	if err != nil {
		return 0, err
	}
	if value%2 == 0 {
		return -int64(value / 2), nil
	}
	return int64((value + 1) / 2), nil
}

// unescapeRBSP removes H.264/HEVC emulation prevention bytes (00 00 03 -> 00 00).
func unescapeRBSP(data []byte) []byte {
	out := make([]byte, 0, len(data))
	zeros := 0
	for _, b := range data {
		if zeros >= 2 && b == 0x03 {
			zeros = 0
			continue
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func clampSlice(data []byte, max int) []byte {
	if len(data) > max {
		return data[:max]
	}
	return data
}
