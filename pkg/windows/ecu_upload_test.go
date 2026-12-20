package windows

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	symbol "github.com/roffe/ecusymbol"
	"github.com/roffe/txlogger/pkg/ecu"
	"github.com/roffe/txlogger/pkg/tuningpack"
)

type recordingRAMWriter struct {
	calls        []ecuUploadItem
	failUntilTry map[uint32]int // fail SetRAM while attempt <= failUntilTry[addr]
	attempts     map[uint32]int
	err          error
}

func (w *recordingRAMWriter) SetRAM(address uint32, data []byte) error {
	if w.attempts == nil {
		w.attempts = make(map[uint32]int)
	}
	w.attempts[address]++
	w.calls = append(w.calls, ecuUploadItem{Address: address, Data: slices.Clone(data)})
	if w.attempts[address] <= w.failUntilTry[address] {
		if w.err != nil {
			return w.err
		}
		return errors.New("can timeout")
	}
	return nil
}

func TestUploadSymbolsSequentialOrderAndRetry(t *testing.T) {
	items := []ecuUploadItem{
		{Name: "SymA", Address: 0xF00100, Data: []byte{1, 2}},
		{Name: "SymB", Address: 0xF00200, Data: []byte{3, 4}},
		{Name: "SymC", Address: 0xF00300, Data: []byte{5, 6}},
	}
	writer := &recordingRAMWriter{
		failUntilTry: map[uint32]int{0xF00200: 2},
	}

	var slept []time.Duration
	results := uploadSymbolsSequential(context.Background(), writer, items, ecuUploadConfig{
		MaxRetries:  3,
		RetryDelays: []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 30 * time.Millisecond},
		InterDelay:  5 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	})

	if len(results) != 3 {
		t.Fatalf("got %d results, want 3", len(results))
	}
	for i, wantAttempts := range []int{1, 3, 1} {
		if results[i].Err != nil {
			t.Fatalf("result[%d] err = %v, want nil", i, results[i].Err)
		}
		if results[i].Attempts != wantAttempts {
			t.Errorf("result[%d] attempts = %d, want %d", i, results[i].Attempts, wantAttempts)
		}
	}

	// Verify strict sequential order: SymA, SymB x3, SymC.
	wantAddrs := []uint32{0xF00100, 0xF00200, 0xF00200, 0xF00200, 0xF00300}
	if len(writer.calls) != len(wantAddrs) {
		t.Fatalf("calls = %d, want %d", len(writer.calls), len(wantAddrs))
	}
	for i, want := range wantAddrs {
		if writer.calls[i].Address != want {
			t.Errorf("call[%d] addr = 0x%X, want 0x%X", i, writer.calls[i].Address, want)
		}
	}

	// Sleeps: InterDelay after A, retry1 & retry2 for B, InterDelay after B.
	wantSlept := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 5 * time.Millisecond}
	if !slices.Equal(slept, wantSlept) {
		t.Errorf("slept = %v, want %v", slept, wantSlept)
	}
}

func TestUploadSymbolsSequentialExhaustedRetriesContinues(t *testing.T) {
	items := []ecuUploadItem{
		{Name: "BadSym", Address: 0xF00100, Data: []byte{1}},
		{Name: "GoodSym", Address: 0xF00200, Data: []byte{2}},
	}
	writer := &recordingRAMWriter{
		failUntilTry: map[uint32]int{0xF00100: 99},
	}

	results := uploadSymbolsSequential(context.Background(), writer, items, ecuUploadConfig{
		MaxRetries:  2,
		RetryDelays: []time.Duration{time.Millisecond},
		Sleep:       func(context.Context, time.Duration) error { return nil },
	})

	if results[0].Err == nil || results[0].Attempts != 3 {
		t.Fatalf("BadSym result = %+v, want error after 3 attempts", results[0])
	}
	if results[1].Err != nil || results[1].Attempts != 1 {
		t.Fatalf("GoodSym result = %+v, want success on attempt 1", results[1])
	}
}

func TestUploadSymbolsSequentialCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	items := []ecuUploadItem{
		{Name: "Sym1", Address: 0xF00100, Data: []byte{1}},
		{Name: "Sym2", Address: 0xF00200, Data: []byte{2}},
	}
	writer := &recordingRAMWriter{
		failUntilTry: map[uint32]int{0xF00100: 99},
	}

	results := uploadSymbolsSequential(ctx, writer, items, ecuUploadConfig{
		MaxRetries:  3,
		RetryDelays: []time.Duration{time.Millisecond},
		Sleep: func(_ context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		},
	})

	if !errors.Is(results[0].Err, context.Canceled) {
		t.Errorf("results[0].Err = %v, want context.Canceled", results[0].Err)
	}
	if !errors.Is(results[1].Err, context.Canceled) || results[1].Attempts != 0 {
		t.Errorf("results[1] = %+v, want 0 attempts and context.Canceled", results[1])
	}
}

type testUploadFW struct {
	*symbol.Collection
}

func (f *testUploadFW) Save(string) error     { return nil }
func (f *testUploadFW) VerifyChecksum() error { return nil }

func makeTestSym(name string, addr uint32, cf float64, vals []float64) *symbol.Symbol {
	sym := &symbol.Symbol{
		Name:             name,
		Address:          addr,
		Type:             symbol.KONST,
		Correctionfactor: cf,
	}
	enc := sym.EncodeFloat64s(vals)
	sym.Length = uint16(len(enc))
	_ = sym.SetData(enc)
	return sym
}

func TestBuildCompareUploadItems(t *testing.T) {
	curCol := symbol.NewCollection()
	curCol.Add(makeTestSym("LiveMap", 0xF00100, 1.0, []float64{10, 20}))
	curCol.Add(makeTestSym("FlashOnly", 0x010000, 1.0, []float64{1, 2}))
	curCol.Add(makeTestSym("SizeMismatch", 0xF00200, 1.0, []float64{1, 2}))

	srcCol := symbol.NewCollection()
	srcCol.Add(makeTestSym("LiveMap", 0xF00900, 1.0, []float64{30, 40}))
	srcCol.Add(makeTestSym("FlashOnly", 0x010000, 1.0, []float64{3, 4}))
	srcCol.Add(makeTestSym("SizeMismatch", 0xF00200, 1.0, []float64{1, 2, 3}))

	items, skipped := buildCompareUploadItems(
		&testUploadFW{curCol},
		&testUploadFW{srcCol},
		ecu.GetProfile("T7").RAMAddress,
		[]string{"LiveMap", "FlashOnly", "SizeMismatch"},
	)

	if len(items) != 1 {
		t.Fatalf("got %d items, want 1 (skipped=%v)", len(items), skipped)
	}
	if items[0].Name != "LiveMap" || items[0].Address != 0xF00100 {
		t.Fatalf("item[0] = %+v, want LiveMap @ 0xF00100", items[0])
	}
	wantBytes := srcCol.GetByName("LiveMap").Bytes()
	if !bytes.Equal(items[0].Data, wantBytes) {
		t.Fatalf("item[0].Data = % X, want % X", items[0].Data, wantBytes)
	}
	if len(skipped) != 2 {
		t.Fatalf("got %d skipped (%v), want 2", len(skipped), skipped)
	}
}

func TestBuildPatchUploadItems(t *testing.T) {
	col := symbol.NewCollection()
	liveSym := makeTestSym("BFuelCal.Map", 0xF00400, 0.01, []float64{1.00, 1.05})
	col.Add(liveSym)
	col.Add(makeTestSym("FlashCal.Map", 0x020000, 1.0, []float64{5, 6}))

	changes := []tuningpack.ValidatedChange{
		{Symbol: "BFuelCal.Map", NewValues: []float64{1.10, 1.15}, Selected: true},
		{Symbol: "FlashCal.Map", NewValues: []float64{7, 8}, Selected: true},
		{Symbol: "BFuelCal.Map", NewValues: []float64{1.20, 1.25}, Selected: false},
	}

	items, skipped := buildPatchUploadItems(&testUploadFW{col}, ecu.GetProfile("T7").RAMAddress, changes)
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1 (skipped=%v)", len(items), skipped)
	}
	if items[0].Address != 0xF00400 {
		t.Fatalf("addr = 0x%X, want 0xF00400", items[0].Address)
	}
	wantBytes := liveSym.EncodeFloat64s([]float64{1.10, 1.15})
	if !bytes.Equal(items[0].Data, wantBytes) {
		t.Fatalf("data = % X, want % X", items[0].Data, wantBytes)
	}
	if len(skipped) != 1 {
		t.Fatalf("got %d skipped (%v), want 1", len(skipped), skipped)
	}
}
