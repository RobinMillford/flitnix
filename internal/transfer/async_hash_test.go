package transfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestPipelinedSHA256MatchesStandard(t *testing.T) {
	payload := deterministicPattern(3*1024*1024+12345, 0x5A)
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	ph := NewPipelinedSHA256()
	defer ph.Close()

	var bufs [2][]byte
	bufs[0] = make([]byte, 256*1024)
	bufs[1] = make([]byte, 256*1024)
	idx := 0

	r := bytes.NewReader(payload)
	var out bytes.Buffer
	for {
		buf := bufs[idx]
		n, err := r.Read(buf)
		if n > 0 {
			// Submit waits for the previous buffer before handing over buf,
			// so hashing buf runs concurrently with out.Write(buf[:n]).
			ph.Submit(buf[:n])
			if _, werr := out.Write(buf[:n]); werr != nil {
				t.Fatal(werr)
			}
			idx ^= 1
		}
		if err != nil {
			break
		}
	}

	gotHex := hex.EncodeToString(ph.Sum(nil))
	if gotHex != wantHex {
		t.Fatalf("pipelined SHA-256 = %s, want %s", gotHex, wantHex)
	}
	if !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("pipelined output bytes mismatch")
	}
}
