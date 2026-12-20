package core

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func decPtr(t *testing.T, s string) *decimal.Decimal {
	t.Helper()
	d := mustDec(t, s)
	return &d
}

func strPtr(s string) *string {
	return &s
}

func timePtr(ts time.Time) *time.Time {
	return &ts
}

func validEntryInput(t *testing.T, now time.Time) EntryInput {
	t.Helper()
	return EntryInput{
		Symbol:     "AAPL",
		Side:       SideLong,
		Quantity:   mustDec(t, "10"),
		Price:      mustDec(t, "100"),
		ExecutedAt: now.Add(-time.Hour),
		Commission: mustDec(t, "1"),
		InitialSL:  decPtr(t, "95"),
		InitialTP:  decPtr(t, "110"),
	}
}

func assertValidationError(t *testing.T, err error, wantField string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error on field %q, got nil", wantField)
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error = %T (%v), want *ValidationError", err, err)
	}
	if ve.Field != wantField {
		t.Errorf("ValidationError.Field = %q, want %q (message: %s)", ve.Field, wantField, ve.Message)
	}
}

func TestValidateEntryInput(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("valid and warnings", func(t *testing.T) {
		tests := []struct {
			name         string
			side         Side
			sl           *decimal.Decimal
			tp           *decimal.Decimal
			wantWarnings []WarningCode
		}{
			{"long complete", SideLong, decPtr(t, "95"), decPtr(t, "110"), nil},
			{"short complete", SideShort, decPtr(t, "105"), decPtr(t, "90"), nil},
			{"long missing both", SideLong, nil, nil, []WarningCode{WarnMissingSL, WarnMissingTP}},
			{"long missing sl", SideLong, nil, decPtr(t, "110"), []WarningCode{WarnMissingSL}},
			{"long missing tp", SideLong, decPtr(t, "95"), nil, []WarningCode{WarnMissingTP}},
			{"short missing sl", SideShort, nil, decPtr(t, "90"), []WarningCode{WarnMissingSL}},
			{"short missing tp", SideShort, decPtr(t, "105"), nil, []WarningCode{WarnMissingTP}},
			{"long sl above entry", SideLong, decPtr(t, "105"), decPtr(t, "110"), []WarningCode{WarnSLAboveEntry}},
			{"long sl equal entry", SideLong, decPtr(t, "100"), decPtr(t, "110"), []WarningCode{WarnSLAboveEntry}},
			{"long tp below entry", SideLong, decPtr(t, "95"), decPtr(t, "99"), []WarningCode{WarnTPBelowEntry}},
			{"long tp equal entry", SideLong, decPtr(t, "95"), decPtr(t, "100"), []WarningCode{WarnTPBelowEntry}},
			{"long both mis-oriented", SideLong, decPtr(t, "105"), decPtr(t, "95"), []WarningCode{WarnSLAboveEntry, WarnTPBelowEntry}},
			{"short sl below entry", SideShort, decPtr(t, "95"), decPtr(t, "90"), []WarningCode{WarnSLBelowEntry}},
			{"short sl equal entry", SideShort, decPtr(t, "100"), decPtr(t, "90"), []WarningCode{WarnSLBelowEntry}},
			{"short tp above entry", SideShort, decPtr(t, "105"), decPtr(t, "105"), []WarningCode{WarnTPAboveEntry}},
			{"short both mis-oriented", SideShort, decPtr(t, "95"), decPtr(t, "105"), []WarningCode{WarnSLBelowEntry, WarnTPAboveEntry}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				in := validEntryInput(t, now)
				in.Side = tc.side
				in.InitialSL = tc.sl
				in.InitialTP = tc.tp
				got, warnings, err := ValidateEntryInput(in, now)
				if err != nil {
					t.Fatalf("ValidateEntryInput() error = %v, want nil (mis-oriented/missing levels must not reject)", err)
				}
				if !slices.Equal(warnings, tc.wantWarnings) {
					t.Errorf("warnings = %v, want %v", warnings, tc.wantWarnings)
				}
				if got.InitialSL != nil && tc.sl == nil {
					t.Errorf("InitialSL = %v, want nil", got.InitialSL)
				}
				if got.InitialSL != nil && !got.InitialSL.Equal(*tc.sl) {
					t.Errorf("InitialSL = %s, want %s", got.InitialSL, tc.sl)
				}
				if got.InitialTP != nil && !got.InitialTP.Equal(*tc.tp) {
					t.Errorf("InitialTP = %s, want %s", got.InitialTP, tc.tp)
				}
			})
		}
	})

	t.Run("normalization", func(t *testing.T) {
		zone := time.FixedZone("UTC+5", 5*3600)
		in := EntryInput{
			Symbol:     "  aapl  ",
			Side:       SideLong,
			Quantity:   mustDec(t, "1.2345675"),
			Price:      mustDec(t, "100.0000005"),
			ExecutedAt: time.Date(2026, 12, 20, 17, 0, 0, 0, zone),
			Commission: mustDec(t, "0.0000005"),
			InitialSL:  decPtr(t, "94.9999995"),
			InitialTP:  decPtr(t, "110.1234564"),
		}
		got, warnings, err := ValidateEntryInput(in, now)
		if err != nil {
			t.Fatalf("ValidateEntryInput() error = %v", err)
		}
		if len(warnings) != 0 {
			t.Errorf("warnings = %v, want none", warnings)
		}
		if got.Symbol != "AAPL" {
			t.Errorf("Symbol = %q, want AAPL", got.Symbol)
		}
		if got.Quantity.String() != "1.234568" {
			t.Errorf("Quantity = %s, want 1.234568", got.Quantity)
		}
		if got.Price.String() != "100.000001" {
			t.Errorf("Price = %s, want 100.000001", got.Price)
		}
		if got.Commission.String() != "0.000001" {
			t.Errorf("Commission = %s, want 0.000001", got.Commission)
		}
		if got.InitialSL.String() != "95" {
			t.Errorf("InitialSL = %s, want 95", got.InitialSL)
		}
		if got.InitialTP.String() != "110.123456" {
			t.Errorf("InitialTP = %s, want 110.123456", got.InitialTP)
		}
		if !got.ExecutedAt.Equal(now) || got.ExecutedAt.Location() != time.UTC {
			t.Errorf("ExecutedAt = %v, want %v in UTC", got.ExecutedAt, now)
		}
	})

	t.Run("future threshold", func(t *testing.T) {
		in := validEntryInput(t, now)
		in.ExecutedAt = now.Add(MaxFutureSkew)
		if _, _, err := ValidateEntryInput(in, now); err != nil {
			t.Errorf("exactly MaxFutureSkew ahead rejected: %v", err)
		}
		in = validEntryInput(t, now)
		in.ExecutedAt = now.Add(MaxFutureSkew + time.Millisecond)
		_, _, err := ValidateEntryInput(in, now)
		assertValidationError(t, err, "executed_at")
	})

	t.Run("invalid", func(t *testing.T) {
		tests := []struct {
			name      string
			mutate    func(*EntryInput)
			wantField string
		}{
			{"empty symbol", func(in *EntryInput) { in.Symbol = "   " }, "symbol"},
			{"invalid side", func(in *EntryInput) { in.Side = Side("long") }, "side"},
			{"zero quantity", func(in *EntryInput) { in.Quantity = mustDec(t, "0") }, "quantity"},
			{"negative quantity", func(in *EntryInput) { in.Quantity = mustDec(t, "-1") }, "quantity"},
			{"tiny quantity rounds to zero", func(in *EntryInput) { in.Quantity = mustDec(t, "0.0000004") }, "quantity"},
			{"zero price", func(in *EntryInput) { in.Price = mustDec(t, "0") }, "price"},
			{"negative price", func(in *EntryInput) { in.Price = mustDec(t, "-5") }, "price"},
			{"negative commission", func(in *EntryInput) { in.Commission = mustDec(t, "-0.01") }, "commission"},
			{"zero entry time", func(in *EntryInput) { in.ExecutedAt = time.Time{} }, "executed_at"},
			{"absurd future", func(in *EntryInput) { in.ExecutedAt = now.Add(25 * time.Hour) }, "executed_at"},
			{"zero sl", func(in *EntryInput) { in.InitialSL = decPtr(t, "0") }, "initial_sl"},
			{"negative sl", func(in *EntryInput) { in.InitialSL = decPtr(t, "-1") }, "initial_sl"},
			{"zero tp", func(in *EntryInput) { in.InitialTP = decPtr(t, "0") }, "initial_tp"},
			{"negative tp", func(in *EntryInput) { in.InitialTP = decPtr(t, "-1") }, "initial_tp"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				in := validEntryInput(t, now)
				tc.mutate(&in)
				_, _, err := ValidateEntryInput(in, now)
				assertValidationError(t, err, tc.wantField)
			})
		}
	})
}

func TestValidateExitInput(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("normalization and valid reasons", func(t *testing.T) {
		zone := time.FixedZone("UTC-3", -3*3600)
		reasons := []*ExitReason{nil}
		for _, r := range []ExitReason{ExitReasonSL, ExitReasonTP, ExitReasonManual, ExitReasonUnknown} {
			r := r
			reasons = append(reasons, &r)
		}
		for _, reason := range reasons {
			in := ExitInput{
				Quantity:   mustDec(t, "1.2345675"),
				Price:      mustDec(t, "10.0000005"),
				ExecutedAt: time.Date(2026, 12, 20, 9, 0, 0, 0, zone), // 12:00 UTC, within skew
				Commission: mustDec(t, "0.0000005"),
				Reason:     reason,
			}
			got, err := ValidateExitInput(in, now)
			if err != nil {
				t.Fatalf("ValidateExitInput(reason=%v) error = %v", reason, err)
			}
			if got.Quantity.String() != "1.234568" {
				t.Errorf("Quantity = %s, want 1.234568", got.Quantity)
			}
			if got.Price.String() != "10.000001" {
				t.Errorf("Price = %s, want 10.000001", got.Price)
			}
			if got.Commission.String() != "0.000001" {
				t.Errorf("Commission = %s, want 0.000001", got.Commission)
			}
			if !got.ExecutedAt.Equal(now) || got.ExecutedAt.Location() != time.UTC {
				t.Errorf("ExecutedAt = %v, want %v in UTC", got.ExecutedAt, now)
			}
		}
	})

	t.Run("invalid", func(t *testing.T) {
		badReason := ExitReason("BAD")
		tests := []struct {
			name      string
			mutate    func(*ExitInput)
			wantField string
		}{
			{"zero quantity", func(in *ExitInput) { in.Quantity = mustDec(t, "0") }, "quantity"},
			{"negative quantity", func(in *ExitInput) { in.Quantity = mustDec(t, "-1") }, "quantity"},
			{"tiny quantity rounds to zero", func(in *ExitInput) { in.Quantity = mustDec(t, "0.0000004") }, "quantity"},
			{"zero price", func(in *ExitInput) { in.Price = mustDec(t, "0") }, "price"},
			{"negative price", func(in *ExitInput) { in.Price = mustDec(t, "-1") }, "price"},
			{"negative commission", func(in *ExitInput) { in.Commission = mustDec(t, "-0.01") }, "commission"},
			{"zero time", func(in *ExitInput) { in.ExecutedAt = time.Time{} }, "executed_at"},
			{"absurd future", func(in *ExitInput) { in.ExecutedAt = now.Add(25 * time.Hour) }, "executed_at"},
			{"invalid reason", func(in *ExitInput) { in.Reason = &badReason }, "reason"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				in := ExitInput{
					Quantity:   mustDec(t, "1"),
					Price:      mustDec(t, "10"),
					ExecutedAt: now.Add(-time.Hour),
				}
				tc.mutate(&in)
				_, err := ValidateExitInput(in, now)
				assertValidationError(t, err, tc.wantField)
			})
		}
	})
}

func TestValidateCashFlowInput(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("valid sign rules", func(t *testing.T) {
		tests := []struct {
			name       string
			typ        CashFlowType
			amount     string
			wantAmount string
		}{
			{"deposit positive", CashFlowDeposit, "100", "100"},
			{"deposit rounds half-up", CashFlowDeposit, "100.1234565", "100.123457"},
			{"withdrawal positive normalized negative", CashFlowWithdrawal, "25", "-25"},
			{"withdrawal negative stays negative", CashFlowWithdrawal, "-25", "-25"},
			{"withdrawal rounds before sign", CashFlowWithdrawal, "0.0000005", "-0.000001"},
			{"dividend positive", CashFlowDividend, "10", "10"},
			{"adjustment positive", CashFlowAdjustment, "5", "5"},
			{"adjustment negative", CashFlowAdjustment, "-5", "-5"},
			{"adjustment rounds half-up", CashFlowAdjustment, "1.2345675", "1.234568"},
			{"adjustment negative rounds half-up", CashFlowAdjustment, "-1.2345675", "-1.234568"},
		}
		zone := time.FixedZone("UTC+1", 3600)
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				occurred := time.Date(2026, 12, 20, 12, 0, 0, 0, zone) // 11:00 UTC
				got, err := ValidateCashFlowInput(CashFlowInput{
					Type:       tc.typ,
					Amount:     mustDec(t, tc.amount),
					OccurredAt: occurred,
				}, now)
				if err != nil {
					t.Fatalf("ValidateCashFlowInput() error = %v", err)
				}
				if got.Amount.String() != tc.wantAmount {
					t.Errorf("Amount = %s, want %s", got.Amount, tc.wantAmount)
				}
				if got.OccurredAt.Location() != time.UTC || !got.OccurredAt.Equal(time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)) {
					t.Errorf("OccurredAt = %v, want 2026-12-20T11:00:00Z", got.OccurredAt)
				}
			})
		}
	})

	t.Run("invalid", func(t *testing.T) {
		tests := []struct {
			name      string
			in        CashFlowInput
			wantField string
		}{
			{"deposit negative", CashFlowInput{Type: CashFlowDeposit, Amount: mustDec(t, "-10"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"deposit zero", CashFlowInput{Type: CashFlowDeposit, Amount: mustDec(t, "0"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"deposit tiny rounds to zero", CashFlowInput{Type: CashFlowDeposit, Amount: mustDec(t, "0.0000004"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"withdrawal zero", CashFlowInput{Type: CashFlowWithdrawal, Amount: mustDec(t, "0"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"withdrawal tiny rounds to zero", CashFlowInput{Type: CashFlowWithdrawal, Amount: mustDec(t, "-0.0000004"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"dividend negative", CashFlowInput{Type: CashFlowDividend, Amount: mustDec(t, "-10"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"dividend zero", CashFlowInput{Type: CashFlowDividend, Amount: mustDec(t, "0"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"adjustment zero", CashFlowInput{Type: CashFlowAdjustment, Amount: mustDec(t, "0"), OccurredAt: now.Add(-time.Hour)}, "amount"},
			{"invalid type", CashFlowInput{Type: CashFlowType("FEE"), Amount: mustDec(t, "1"), OccurredAt: now.Add(-time.Hour)}, "type"},
			{"zero occurred_at", CashFlowInput{Type: CashFlowDeposit, Amount: mustDec(t, "1")}, "occurred_at"},
			{"absurd future", CashFlowInput{Type: CashFlowDeposit, Amount: mustDec(t, "1"), OccurredAt: now.Add(25 * time.Hour)}, "occurred_at"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				_, err := ValidateCashFlowInput(tc.in, now)
				assertValidationError(t, err, tc.wantField)
			})
		}
	})
}

func TestPlannedRR(t *testing.T) {
	tests := []struct {
		name  string
		entry Entry
		want  *string
	}{
		{
			name:  "long 2R",
			entry: Entry{EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "110")},
			want:  strPtr("2"),
		},
		{
			name:  "short 2R",
			entry: Entry{Side: SideShort, EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "105"), InitialTP: decPtr(t, "90")},
			want:  strPtr("2"),
		},
		{
			name:  "fractional rounds to 12dp",
			entry: Entry{EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "97"), InitialTP: decPtr(t, "110")},
			want:  strPtr("3.333333333333"),
		},
		{
			name:  "short fractional",
			entry: Entry{Side: SideShort, EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "104"), InitialTP: decPtr(t, "90")},
			want:  strPtr("2.5"),
		},
		{
			name:  "tp at entry is zero",
			entry: Entry{EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "100")},
			want:  strPtr("0"),
		},
		{
			name:  "missing sl",
			entry: Entry{EntryPrice: mustDec(t, "100"), InitialTP: decPtr(t, "110")},
			want:  nil,
		},
		{
			name:  "missing tp",
			entry: Entry{EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "95")},
			want:  nil,
		},
		{
			name:  "missing both",
			entry: Entry{EntryPrice: mustDec(t, "100")},
			want:  nil,
		},
		{
			name:  "zero risk denominator",
			entry: Entry{EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "100"), InitialTP: decPtr(t, "110")},
			want:  nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := PlannedRR(tc.entry)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("PlannedRR() = %s, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("PlannedRR() = nil, want %s", *tc.want)
			}
			if got.String() != *tc.want {
				t.Errorf("PlannedRR() = %s, want %s", got, *tc.want)
			}
		})
	}
}

func TestDeriveEntryStatus(t *testing.T) {
	t.Run("derivation", func(t *testing.T) {
		tests := []struct {
			name      string
			quantity  string
			remaining string
			want      EntryStatus
		}{
			{"open", "10", "10", EntryStatusOpen},
			{"closed", "10", "0", EntryStatusClosed},
			{"partially closed", "10", "4", EntryStatusPartiallyClosed},
			{"trailing zeros equal", "10.000000", "10", EntryStatusOpen},
			{"zero remaining trailing zeros", "10", "0.000000", EntryStatusClosed},
			{"fractional partial", "1.5", "0.75", EntryStatusPartiallyClosed},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got, err := DeriveEntryStatus(mustDec(t, tc.quantity), mustDec(t, tc.remaining))
				if err != nil {
					t.Fatalf("DeriveEntryStatus() error = %v", err)
				}
				if got != tc.want {
					t.Errorf("DeriveEntryStatus(%s, %s) = %s, want %s", tc.quantity, tc.remaining, got, tc.want)
				}
			})
		}
	})

	t.Run("bounds", func(t *testing.T) {
		tests := []struct {
			name      string
			quantity  string
			remaining string
		}{
			{"zero quantity", "0", "0"},
			{"negative quantity", "-1", "0"},
			{"negative remaining", "10", "-1"},
			{"remaining exceeds quantity", "10", "11"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := DeriveEntryStatus(mustDec(t, tc.quantity), mustDec(t, tc.remaining)); err == nil {
					t.Errorf("DeriveEntryStatus(%s, %s) error = nil, want error", tc.quantity, tc.remaining)
				}
			})
		}
	})
}

func TestSelectExitCandidates(t *testing.T) {
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	c1 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	c2 := c1.Add(time.Second)

	ref := "ord-1"
	ref2 := "ord-2"
	entries := []Entry{
		{ID: "e-a", Symbol: "AAPL", OrderRef: &ref, EntryTime: t2, CreatedAt: c1, RemainingQuantity: mustDec(t, "5")},
		{ID: "e-b", Symbol: "AAPL", OrderRef: &ref, EntryTime: t1, CreatedAt: c1, RemainingQuantity: mustDec(t, "5")},
		{ID: "e-c", Symbol: "AAPL", OrderRef: &ref, EntryTime: t1, CreatedAt: c2, RemainingQuantity: mustDec(t, "5")},
		{ID: "e-d", Symbol: "AAPL", OrderRef: &ref, EntryTime: t1, CreatedAt: c2, RemainingQuantity: mustDec(t, "5")},
		{ID: "e-e", Symbol: "AAPL", OrderRef: &ref, EntryTime: t1, CreatedAt: c1, RemainingQuantity: mustDec(t, "5"), DeletedAt: timePtr(c2)},
		{ID: "e-f", Symbol: "AAPL", OrderRef: &ref, EntryTime: t1, CreatedAt: c1, RemainingQuantity: mustDec(t, "0")},
		{ID: "e-g", Symbol: "MSFT", OrderRef: &ref2, EntryTime: t1, CreatedAt: c1, RemainingQuantity: mustDec(t, "3")},
		{ID: "e-h", Symbol: "AAPL", EntryTime: t1, CreatedAt: c1, RemainingQuantity: mustDec(t, "2")},
	}

	tests := []struct {
		name string
		rule MatchRule
		want []string
	}{
		{"entry_id alone", MatchRule{EntryID: "e-a"}, []string{"e-a"}},
		{"entry_id precedence over order_ref and symbol", MatchRule{EntryID: "e-g", OrderRef: "ord-1", Symbol: "AAPL"}, []string{"e-g"}},
		{"entry_id deleted excluded", MatchRule{EntryID: "e-e"}, nil},
		{"entry_id closed excluded", MatchRule{EntryID: "e-f"}, nil},
		{"entry_id unknown", MatchRule{EntryID: "nope"}, nil},
		{"order_ref FIFO order", MatchRule{OrderRef: "ord-1"}, []string{"e-b", "e-c", "e-d", "e-a"}},
		{"order_ref trimmed", MatchRule{OrderRef: "  ord-1  "}, []string{"e-b", "e-c", "e-d", "e-a"}},
		{"order_ref precedence over symbol", MatchRule{OrderRef: "ord-1", Symbol: "MSFT"}, []string{"e-b", "e-c", "e-d", "e-a"}},
		{"symbol normalized and FIFO order", MatchRule{Symbol: "  aapl "}, []string{"e-b", "e-h", "e-c", "e-d", "e-a"}},
		{"symbol no match", MatchRule{Symbol: "NVDA"}, nil},
		{"no rule", MatchRule{}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SelectExitCandidates(entries, tc.rule)
			gotIDs := make([]string, len(got))
			for i, e := range got {
				gotIDs[i] = e.ID
			}
			if !slices.Equal(gotIDs, tc.want) {
				t.Errorf("IDs = %v, want %v", gotIDs, tc.want)
			}
		})
	}
}

func TestAllocateExit(t *testing.T) {
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	t3 := t1.Add(2 * time.Hour)
	exitAt := t3.Add(time.Hour)

	entry1 := Entry{
		ID: "e1", Symbol: "AAPL", Side: SideLong,
		Quantity: mustDec(t, "4"), RemainingQuantity: mustDec(t, "4"),
		EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "110"),
		EntryTime: t1, CreatedAt: t1,
	}
	entry2 := Entry{
		ID: "e2", Symbol: "AAPL", Side: SideShort,
		Quantity: mustDec(t, "6"), RemainingQuantity: mustDec(t, "6"),
		EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "105"), InitialTP: decPtr(t, "90"),
		EntryTime: t2, CreatedAt: t2,
	}
	ref3 := "ord-msft"
	entry3 := Entry{
		ID: "e3", Symbol: "MSFT", OrderRef: &ref3, Side: SideLong,
		Quantity: mustDec(t, "10"), RemainingQuantity: mustDec(t, "10"),
		EntryPrice: mustDec(t, "50"), InitialSL: decPtr(t, "45"), InitialTP: decPtr(t, "60"),
		EntryTime: t3, CreatedAt: t3,
	}
	entries := []Entry{entry2, entry3, entry1} // unsorted input

	t.Run("spanning FIFO with inference and commission remainder", func(t *testing.T) {
		fill := ExitFill{
			Quantity:   mustDec(t, "7"),
			Price:      mustDec(t, "110"),
			ExecutedAt: exitAt,
			Commission: mustDec(t, "1.00"),
		}
		allocs, err := AllocateExit(entries, MatchRule{Symbol: "aapl"}, fill, nil)
		if err != nil {
			t.Fatalf("AllocateExit() error = %v", err)
		}
		if len(allocs) != 2 {
			t.Fatalf("len(allocs) = %d, want 2", len(allocs))
		}
		// First lot: 4 units, round(1 * 4/7) = 0.571429; LONG exit at TP.
		if allocs[0].EntryID != "e1" || allocs[0].Quantity.String() != "4" {
			t.Errorf("allocs[0] entry/qty = %s/%s, want e1/4", allocs[0].EntryID, allocs[0].Quantity)
		}
		if allocs[0].Commission.String() != "0.571429" {
			t.Errorf("allocs[0].Commission = %s, want 0.571429", allocs[0].Commission)
		}
		if allocs[0].Reason != ExitReasonTP || allocs[0].ReasonSource != ReasonSourceInferred {
			t.Errorf("allocs[0] reason = %s/%s, want TP/INFERRED", allocs[0].Reason, allocs[0].ReasonSource)
		}
		// Second lot: 3 units, absorbs remainder 1 - 0.571429 = 0.428571; SHORT exit at SL.
		if allocs[1].EntryID != "e2" || allocs[1].Quantity.String() != "3" {
			t.Errorf("allocs[1] entry/qty = %s/%s, want e2/3", allocs[1].EntryID, allocs[1].Quantity)
		}
		if allocs[1].Commission.String() != "0.428571" {
			t.Errorf("allocs[1].Commission = %s, want 0.428571", allocs[1].Commission)
		}
		if allocs[1].Reason != ExitReasonSL || allocs[1].ReasonSource != ReasonSourceInferred {
			t.Errorf("allocs[1] reason = %s/%s, want SL/INFERRED", allocs[1].Reason, allocs[1].ReasonSource)
		}
		for i, a := range allocs {
			if !a.Price.Equal(fill.Price) || !a.ExitTime.Equal(exitAt) {
				t.Errorf("allocs[%d] price/time = %s/%v, want %s/%v", i, a.Price, a.ExitTime, fill.Price, exitAt)
			}
			if !a.RealizedPnL.IsZero() || a.RealizedR != nil {
				t.Errorf("allocs[%d] PnL/R should be unset, got %s/%v", i, a.RealizedPnL, a.RealizedR)
			}
		}
		sum := allocs[0].Commission.Add(allocs[1].Commission)
		if !sum.Equal(fill.Commission) {
			t.Errorf("allocated commissions sum to %s, want %s", sum, fill.Commission)
		}
	})

	t.Run("exact available quantity allocates all lots", func(t *testing.T) {
		fill := ExitFill{
			Quantity:   mustDec(t, "10"),
			Price:      mustDec(t, "110"),
			ExecutedAt: exitAt,
			Commission: mustDec(t, "1.00"),
		}
		allocs, err := AllocateExit(entries, MatchRule{Symbol: "AAPL"}, fill, nil)
		if err != nil {
			t.Fatalf("AllocateExit() error = %v", err)
		}
		if len(allocs) != 2 {
			t.Fatalf("len(allocs) = %d, want 2", len(allocs))
		}
		if allocs[0].Quantity.String() != "4" || allocs[1].Quantity.String() != "6" {
			t.Errorf("quantities = %s, %s; want 4, 6", allocs[0].Quantity, allocs[1].Quantity)
		}
		if allocs[0].Commission.String() != "0.4" || allocs[1].Commission.String() != "0.6" {
			t.Errorf("commissions = %s, %s; want 0.4, 0.6", allocs[0].Commission, allocs[1].Commission)
		}
	})

	t.Run("partial first lot only", func(t *testing.T) {
		fill := ExitFill{
			Quantity:   mustDec(t, "2"),
			Price:      mustDec(t, "110"),
			ExecutedAt: exitAt,
			Commission: mustDec(t, "0.50"),
		}
		allocs, err := AllocateExit(entries, MatchRule{Symbol: "AAPL"}, fill, nil)
		if err != nil {
			t.Fatalf("AllocateExit() error = %v", err)
		}
		if len(allocs) != 1 || allocs[0].EntryID != "e1" || allocs[0].Quantity.String() != "2" {
			t.Fatalf("allocs = %+v, want single e1 allocation of qty 2", allocs)
		}
		if allocs[0].Commission.String() != "0.5" {
			t.Errorf("Commission = %s, want 0.5", allocs[0].Commission)
		}
	})

	t.Run("commission 0.10 across three equal lots", func(t *testing.T) {
		mk := func(id string, at time.Time) Entry {
			return Entry{
				ID: id, Symbol: "XYZ", Side: SideLong,
				Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"),
				EntryPrice: mustDec(t, "10"), EntryTime: at, CreatedAt: at,
			}
		}
		lots := []Entry{mk("f1", t1), mk("f2", t2), mk("f3", t3)}
		allocs, err := AllocateExit(lots, MatchRule{Symbol: "xyz"}, ExitFill{
			Quantity:   mustDec(t, "3"),
			Price:      mustDec(t, "11"),
			ExecutedAt: exitAt,
			Commission: mustDec(t, "0.10"),
			Reason:     exitReasonPtr(ExitReasonManual),
		}, nil)
		if err != nil {
			t.Fatalf("AllocateExit() error = %v", err)
		}
		want := []string{"0.033333", "0.033333", "0.033334"}
		for i, a := range allocs {
			if a.Commission.String() != want[i] {
				t.Errorf("allocs[%d].Commission = %s, want %s", i, a.Commission, want[i])
			}
		}
		sum := decimal.Zero
		for _, a := range allocs {
			sum = sum.Add(a.Commission)
		}
		if sum.String() != "0.1" {
			t.Errorf("commission sum = %s, want 0.1", sum)
		}
	})

	t.Run("precedence and explicit reason sources", func(t *testing.T) {
		reason := ExitReasonManual
		tests := []struct {
			name     string
			rule     MatchRule
			fill     ExitFill
			wantID   string
			wantSrc  ReasonSource
			wantReas ExitReason
		}{
			{
				name:     "entry_id beats order_ref and symbol",
				rule:     MatchRule{EntryID: "e3", OrderRef: "ord-msft", Symbol: "AAPL"},
				fill:     ExitFill{Quantity: mustDec(t, "2"), Price: mustDec(t, "55"), ExecutedAt: exitAt, Commission: mustDec(t, "0.05")},
				wantID:   "e3",
				wantSrc:  ReasonSourceInferred,
				wantReas: ExitReasonUnknown, // price 55 between SL 45 and TP 60
			},
			{
				name:     "explicit reason defaults to EXPLICIT",
				rule:     MatchRule{EntryID: "e1"},
				fill:     ExitFill{Quantity: mustDec(t, "1"), Price: mustDec(t, "90"), ExecutedAt: exitAt, Reason: &reason},
				wantID:   "e1",
				wantSrc:  ReasonSourceExplicit,
				wantReas: ExitReasonManual,
			},
			{
				name:     "broker source passes through",
				rule:     MatchRule{EntryID: "e1"},
				fill:     ExitFill{Quantity: mustDec(t, "1"), Price: mustDec(t, "90"), ExecutedAt: exitAt, Reason: exitReasonPtr(ExitReasonSL), ReasonSource: ReasonSourceBroker},
				wantID:   "e1",
				wantSrc:  ReasonSourceBroker,
				wantReas: ExitReasonSL,
			},
			{
				name:     "manual source passes through",
				rule:     MatchRule{EntryID: "e1"},
				fill:     ExitFill{Quantity: mustDec(t, "1"), Price: mustDec(t, "90"), ExecutedAt: exitAt, Reason: exitReasonPtr(ExitReasonTP), ReasonSource: ReasonSourceManual},
				wantID:   "e1",
				wantSrc:  ReasonSourceManual,
				wantReas: ExitReasonTP,
			},
			{
				name:     "INFERRED source on explicit reason defaults to EXPLICIT",
				rule:     MatchRule{EntryID: "e1"},
				fill:     ExitFill{Quantity: mustDec(t, "1"), Price: mustDec(t, "90"), ExecutedAt: exitAt, Reason: exitReasonPtr(ExitReasonUnknown), ReasonSource: ReasonSourceInferred},
				wantID:   "e1",
				wantSrc:  ReasonSourceExplicit,
				wantReas: ExitReasonUnknown,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				allocs, err := AllocateExit(entries, tc.rule, tc.fill, nil)
				if err != nil {
					t.Fatalf("AllocateExit() error = %v", err)
				}
				if len(allocs) != 1 {
					t.Fatalf("len(allocs) = %d, want 1", len(allocs))
				}
				got := allocs[0]
				if got.EntryID != tc.wantID {
					t.Errorf("EntryID = %s, want %s", got.EntryID, tc.wantID)
				}
				if got.Reason != tc.wantReas || got.ReasonSource != tc.wantSrc {
					t.Errorf("reason = %s/%s, want %s/%s", got.Reason, got.ReasonSource, tc.wantReas, tc.wantSrc)
				}
			})
		}
	})

	t.Run("history is resolved per matched entry", func(t *testing.T) {
		h1 := Entry{
			ID: "h1", Symbol: "AAPL", Side: SideLong,
			Quantity: mustDec(t, "5"), RemainingQuantity: mustDec(t, "5"),
			EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "95"),
			EntryTime: t1, CreatedAt: t1,
		}
		h2 := Entry{
			ID: "h2", Symbol: "AAPL", Side: SideLong,
			Quantity: mustDec(t, "5"), RemainingQuantity: mustDec(t, "5"),
			EntryPrice: mustDec(t, "100"), InitialSL: decPtr(t, "95"),
			EntryTime: t2, CreatedAt: t2,
		}
		histories := map[string][]EntrySLTPHistory{
			"h1": {{ID: "hist-1", EntryID: "h1", Field: SLTPFieldSL, OldPrice: decPtr(t, "95"), NewPrice: decPtr(t, "112"), ChangedAt: t2, Source: SLTPHistorySourceFramework}},
		}
		allocs, err := AllocateExit([]Entry{h1, h2}, MatchRule{Symbol: "AAPL"}, ExitFill{
			Quantity:   mustDec(t, "10"),
			Price:      mustDec(t, "110"),
			ExecutedAt: exitAt,
		}, histories)
		if err != nil {
			t.Fatalf("AllocateExit() error = %v", err)
		}
		if len(allocs) != 2 {
			t.Fatalf("len(allocs) = %d, want 2", len(allocs))
		}
		// h1's SL was raised to 112, so price 110 <= 112 is SL.
		if allocs[0].EntryID != "h1" || allocs[0].Reason != ExitReasonSL {
			t.Errorf("alloc[0] = %s/%s, want h1/SL", allocs[0].EntryID, allocs[0].Reason)
		}
		// h2 has no history and no TP; price 110 is above initial SL 95 → UNKNOWN.
		if allocs[1].EntryID != "h2" || allocs[1].Reason != ExitReasonUnknown {
			t.Errorf("alloc[1] = %s/%s, want h2/UNKNOWN", allocs[1].EntryID, allocs[1].Reason)
		}
	})

	t.Run("over-close returns typed error with no partial allocation", func(t *testing.T) {
		fill := ExitFill{
			Quantity:   mustDec(t, "11"),
			Price:      mustDec(t, "110"),
			ExecutedAt: exitAt,
		}
		allocs, err := AllocateExit(entries, MatchRule{Symbol: "AAPL"}, fill, nil)
		if allocs != nil {
			t.Errorf("allocs = %+v, want nil on over-close", allocs)
		}
		var oc *OverCloseError
		if !errors.As(err, &oc) {
			t.Fatalf("error = %T (%v), want *OverCloseError", err, err)
		}
		if oc.Requested.String() != "11" {
			t.Errorf("Requested = %s, want 11", oc.Requested)
		}
		if oc.Available.String() != "10" {
			t.Errorf("Available = %s, want 10", oc.Available)
		}
		if len(oc.Entries) != 2 || oc.Entries[0].ID != "e1" || oc.Entries[1].ID != "e2" {
			t.Errorf("Entries = %+v, want [e1 e2]", oc.Entries)
		}
	})

	t.Run("no candidates is an over-close with zero available", func(t *testing.T) {
		_, err := AllocateExit(entries, MatchRule{Symbol: "NVDA"}, ExitFill{
			Quantity:   mustDec(t, "1"),
			Price:      mustDec(t, "10"),
			ExecutedAt: exitAt,
		}, nil)
		var oc *OverCloseError
		if !errors.As(err, &oc) {
			t.Fatalf("error = %T (%v), want *OverCloseError", err, err)
		}
		if !oc.Available.IsZero() || len(oc.Entries) != 0 {
			t.Errorf("Available/Entries = %s/%d, want 0/0", oc.Available, len(oc.Entries))
		}
	})

	t.Run("input validation", func(t *testing.T) {
		badReason := ExitReason("BAD")
		tests := []struct {
			name      string
			fill      ExitFill
			wantField string
		}{
			{"zero quantity", ExitFill{Quantity: mustDec(t, "0")}, "quantity"},
			{"negative quantity", ExitFill{Quantity: mustDec(t, "-1")}, "quantity"},
			{"negative commission", ExitFill{Quantity: mustDec(t, "1"), Commission: mustDec(t, "-1")}, "commission"},
			{"invalid explicit reason", ExitFill{Quantity: mustDec(t, "1"), Reason: &badReason}, "reason"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				_, err := AllocateExit(entries, MatchRule{Symbol: "AAPL"}, tc.fill, nil)
				assertValidationError(t, err, tc.wantField)
			})
		}
	})
}

func exitReasonPtr(r ExitReason) *ExitReason { return &r }

func TestLedgerErrorStrings(t *testing.T) {
	if got := (&ValidationError{Field: "quantity", Message: "must be > 0"}).Error(); got != "quantity: must be > 0" {
		t.Errorf("ValidationError.Error() = %q", got)
	}
	err := &OverCloseError{Requested: mustDec(t, "11"), Available: mustDec(t, "10")}
	if got := err.Error(); got != "over-closing: requested 11, available 10" {
		t.Errorf("OverCloseError.Error() = %q", got)
	}
}

func TestAllocateFillCommission(t *testing.T) {
	decs := func(t *testing.T, ss []string) []decimal.Decimal {
		t.Helper()
		out := make([]decimal.Decimal, len(ss))
		for i, s := range ss {
			out[i] = mustDec(t, s)
		}
		return out
	}

	valid := []struct {
		name       string
		commission string
		quantities []string
		want       []string
	}{
		{"single allocation takes full commission", "1.23", []string{"5"}, []string{"1.23"}},
		{"two allocations exact", "1", []string{"2", "3"}, []string{"0.4", "0.6"}},
		{"three equal lots remainder on last", "0.10", []string{"1", "1", "1"}, []string{"0.033333", "0.033333", "0.033334"}},
		{"mixed quantities", "0.02", []string{"1", "2", "3"}, []string{"0.003333", "0.006667", "0.01"}},
		{"zero commission", "0", []string{"1", "2"}, []string{"0", "0"}},
		{"unequal exact", "10", []string{"4", "6"}, []string{"4", "6"}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			commission := mustDec(t, tc.commission)
			quantities := decs(t, tc.quantities)
			got, err := AllocateFillCommission(commission, quantities)
			if err != nil {
				t.Fatalf("AllocateFillCommission() error = %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("len = %d, want %d", len(got), len(tc.want))
			}
			sum := decimal.Zero
			for i := range got {
				if got[i].String() != tc.want[i] {
					t.Errorf("alloc[%d] = %s, want %s", i, got[i], tc.want[i])
				}
				sum = sum.Add(got[i])
			}
			if !sum.Equal(commission) {
				t.Errorf("allocations sum = %s, want %s exactly", sum, commission)
			}
		})
	}

	invalid := []struct {
		name       string
		commission string
		quantities []string
	}{
		{"empty", "1", nil},
		{"negative commission", "-0.01", []string{"1"}},
		{"zero quantity", "1", []string{"1", "0"}},
		{"negative quantity", "1", []string{"1", "-2"}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := AllocateFillCommission(mustDec(t, tc.commission), decs(t, tc.quantities)); err == nil {
				t.Error("error = nil, want error")
			}
		})
	}
}

func TestAllocateEntryCommission(t *testing.T) {
	decs := func(t *testing.T, ss []string) []decimal.Decimal {
		t.Helper()
		out := make([]decimal.Decimal, len(ss))
		for i, s := range ss {
			out[i] = mustDec(t, s)
		}
		return out
	}

	valid := []struct {
		name       string
		commission string
		entryQty   string
		exitQtys   []string
		want       []string
	}{
		{"fully closed thirds", "0.10", "3", []string{"1", "1", "1"}, []string{"0.033333", "0.033333", "0.033334"}},
		{"partially closed single exit", "0.10", "3", []string{"1"}, []string{"0.033333"}},
		{"partially closed two exits", "0.10", "3", []string{"1", "1"}, []string{"0.033333", "0.033334"}},
		{"fully closed unequal", "1.000001", "7", []string{"2", "3", "2"}, []string{"0.285715", "0.428572", "0.285714"}},
		{"partially closed unequal", "1.000001", "7", []string{"2", "3"}, []string{"0.285715", "0.428571"}},
		{"exact split", "2", "4", []string{"1", "1", "2"}, []string{"0.5", "0.5", "1"}},
		{"zero commission", "0", "3", []string{"1", "1"}, []string{"0", "0"}},
		{"no exits", "0.10", "3", nil, []string{}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			commission := mustDec(t, tc.commission)
			entryQty := mustDec(t, tc.entryQty)
			got, err := AllocateEntryCommission(commission, entryQty, decs(t, tc.exitQtys))
			if err != nil {
				t.Fatalf("AllocateEntryCommission() error = %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("len = %d, want %d", len(got), len(tc.want))
			}
			sum := decimal.Zero
			closed := decimal.Zero
			for i := range got {
				if got[i].String() != tc.want[i] {
					t.Errorf("alloc[%d] = %s, want %s", i, got[i], tc.want[i])
				}
				sum = sum.Add(got[i])
				if i < len(tc.exitQtys) {
					closed = closed.Add(mustDec(t, tc.exitQtys[i]))
				}
			}
			var wantSum decimal.Decimal
			if closed.Equal(entryQty) {
				wantSum = commission
			} else if closed.IsPositive() {
				wantSum = commission.Mul(closed).DivRound(entryQty, MoneyPlaces)
			} else {
				wantSum = decimal.Zero
			}
			if !sum.Equal(wantSum) {
				t.Errorf("allocations sum = %s, want %s", sum, wantSum)
			}
		})
	}

	invalid := []struct {
		name       string
		commission string
		entryQty   string
		exitQtys   []string
	}{
		{"zero entry quantity", "1", "0", []string{"1"}},
		{"negative entry quantity", "1", "-1", []string{"1"}},
		{"negative commission", "-0.1", "3", []string{"1"}},
		{"zero exit quantity", "1", "3", []string{"1", "0"}},
		{"negative exit quantity", "1", "3", []string{"1", "-1"}},
		{"exits exceed entry quantity", "1", "3", []string{"2", "2"}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := AllocateEntryCommission(mustDec(t, tc.commission), mustDec(t, tc.entryQty), decs(t, tc.exitQtys)); err == nil {
				t.Error("error = nil, want error")
			}
		})
	}
}

func TestExitPnL(t *testing.T) {
	tests := []struct {
		name     string
		side     Side
		entryPr  string
		sl       *decimal.Decimal
		quantity string
		exitPr   string
		entryFee string
		exitFee  string
		wantPnL  string
		wantR    *string
	}{
		{
			name: "long win", side: SideLong, entryPr: "100", sl: decPtr(t, "95"),
			quantity: "5", exitPr: "110", entryFee: "5", exitFee: "2",
			wantPnL: "43", wantR: strPtr("1.72"),
		},
		{
			name: "short win", side: SideShort, entryPr: "100", sl: decPtr(t, "105"),
			quantity: "5", exitPr: "90", entryFee: "5", exitFee: "2",
			wantPnL: "43", wantR: strPtr("1.72"),
		},
		{
			name: "long loss", side: SideLong, entryPr: "100", sl: decPtr(t, "95"),
			quantity: "5", exitPr: "90", entryFee: "0", exitFee: "0",
			wantPnL: "-50", wantR: strPtr("-2"),
		},
		{
			name: "short loss", side: SideShort, entryPr: "100", sl: decPtr(t, "105"),
			quantity: "5", exitPr: "110", entryFee: "0", exitFee: "0",
			wantPnL: "-50", wantR: strPtr("-2"),
		},
		{
			name: "R rounds to 12dp", side: SideLong, entryPr: "100", sl: decPtr(t, "97"),
			quantity: "1", exitPr: "110", entryFee: "0", exitFee: "0",
			wantPnL: "10", wantR: strPtr("3.333333333333"),
		},
		{
			name: "positive PnL half-up and R from exact PnL", side: SideLong,
			entryPr: "100", sl: decPtr(t, "99.999999"),
			quantity: "0.5", exitPr: "100.000001", entryFee: "0", exitFee: "0",
			wantPnL: "0.000001", wantR: strPtr("1"),
		},
		{
			name: "negative PnL half-up away from zero", side: SideLong,
			entryPr: "100", sl: decPtr(t, "99.999999"),
			quantity: "0.5", exitPr: "99.999999", entryFee: "0", exitFee: "0",
			wantPnL: "-0.000001", wantR: strPtr("-1"),
		},
		{
			name: "no initial SL gives nil R", side: SideLong, entryPr: "100", sl: nil,
			quantity: "5", exitPr: "110", entryFee: "0", exitFee: "0",
			wantPnL: "50", wantR: nil,
		},
		{
			name: "zero risk gives nil R", side: SideLong, entryPr: "100", sl: decPtr(t, "100"),
			quantity: "5", exitPr: "110", entryFee: "0", exitFee: "0",
			wantPnL: "50", wantR: nil,
		},
		{
			name: "fees offset gain exactly", side: SideLong, entryPr: "100", sl: decPtr(t, "95"),
			quantity: "2", exitPr: "100.5", entryFee: "0.75", exitFee: "0.25",
			wantPnL: "0", wantR: strPtr("0"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entry := Entry{
				Side:       tc.side,
				EntryPrice: mustDec(t, tc.entryPr),
				InitialSL:  tc.sl,
			}
			pnl, r := ExitPnL(entry, mustDec(t, tc.quantity), mustDec(t, tc.exitPr),
				mustDec(t, tc.entryFee), mustDec(t, tc.exitFee))
			if pnl.String() != tc.wantPnL {
				t.Errorf("PnL = %s, want %s", pnl, tc.wantPnL)
			}
			if tc.wantR == nil {
				if r != nil {
					t.Errorf("R = %s, want nil", r)
				}
				return
			}
			if r == nil {
				t.Fatalf("R = nil, want %s", *tc.wantR)
			}
			if r.String() != *tc.wantR {
				t.Errorf("R = %s, want %s", r, *tc.wantR)
			}
		})
	}
}

func TestRecalculateEntryExits(t *testing.T) {
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	t3 := t1.Add(2 * time.Hour)
	t4 := t1.Add(3 * time.Hour)

	entry := Entry{
		ID: "entry-1", Symbol: "AAPL", Side: SideLong,
		Quantity: mustDec(t, "3"), EntryPrice: mustDec(t, "100"),
		Commission: mustDec(t, "0.10"),
		InitialSL:  decPtr(t, "95"), InitialTP: decPtr(t, "110"),
	}

	t.Run("partial then fully closed entry", func(t *testing.T) {
		a := Exit{ID: "a", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExitTime: t1, CreatedAt: t1}
		b := Exit{ID: "b", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "108"), ExitTime: t2, CreatedAt: t2}

		// Partially closed: 2 of 3 units exited, allocated fee total 0.066667.
		got, err := RecalculateEntryExits(entry, []Exit{b, a})
		if err != nil {
			t.Fatalf("RecalculateEntryExits() error = %v", err)
		}
		if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
			t.Fatalf("order = %+v, want [a b]", got)
		}
		want := []struct {
			pnl string
			r   string
		}{
			{"9.966667", "1.9933334"}, // 10 - 0.033333; risk 5
			{"7.966666", "1.5933332"}, // 8 - 0.033334; risk 5
		}
		for i := range got {
			if got[i].RealizedPnL.String() != want[i].pnl {
				t.Errorf("exit %s PnL = %s, want %s", got[i].ID, got[i].RealizedPnL, want[i].pnl)
			}
			if got[i].RealizedR == nil || got[i].RealizedR.String() != want[i].r {
				t.Errorf("exit %s R = %v, want %s", got[i].ID, got[i].RealizedR, want[i].r)
			}
		}
		if !b.RealizedPnL.IsZero() || b.RealizedR != nil {
			t.Errorf("input slice mutated: b = %+v", b)
		}

		// New exit added (with its own allocated exit fee 0.05): entry now
		// fully closed, entry fees become 0.033333 / 0.033333 / 0.033334.
		c := Exit{
			ID: "c", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "90"),
			ExitTime: t3, CreatedAt: t3, Commission: mustDec(t, "0.05"),
		}
		got, err = RecalculateEntryExits(entry, []Exit{c, b, a})
		if err != nil {
			t.Fatalf("RecalculateEntryExits() error = %v", err)
		}
		if len(got) != 3 || got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "c" {
			t.Fatalf("order = %+v, want [a b c]", got)
		}
		want = []struct {
			pnl string
			r   string
		}{
			{"9.966667", "1.9933334"},
			{"7.966667", "1.5933334"},    // 8 - 0.033333
			{"-10.083334", "-2.0166668"}, // -10 - 0.033334 - 0.05; risk 5
		}
		for i := range got {
			if got[i].RealizedPnL.String() != want[i].pnl {
				t.Errorf("exit %s PnL = %s, want %s", got[i].ID, got[i].RealizedPnL, want[i].pnl)
			}
			if got[i].RealizedR == nil || got[i].RealizedR.String() != want[i].r {
				t.Errorf("exit %s R = %v, want %s", got[i].ID, got[i].RealizedR, want[i].r)
			}
		}
	})

	t.Run("canonical order tie-breaks by ID", func(t *testing.T) {
		mk := func(id string, exitAt time.Time) Exit {
			return Exit{
				ID: id, EntryID: "entry-1", Quantity: mustDec(t, "1"),
				Price: mustDec(t, "110"), ExitTime: exitAt, CreatedAt: t1,
			}
		}
		exits := []Exit{mk("c", t1), mk("b", t1), mk("a", t1)}
		got, err := RecalculateEntryExits(entry, exits)
		if err != nil {
			t.Fatalf("RecalculateEntryExits() error = %v", err)
		}
		if len(got) != 3 || got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "c" {
			t.Fatalf("order = %+v, want [a b c]", got)
		}
		// Fees: a 0.033333, b 0.033333, c absorbs 0.033334.
		if got[0].RealizedPnL.String() != "9.966667" || got[2].RealizedPnL.String() != "9.966666" {
			t.Errorf("PnLs = %s, %s, %s; want last to absorb remainder", got[0].RealizedPnL, got[1].RealizedPnL, got[2].RealizedPnL)
		}
	})

	t.Run("canonical order tie-breaks by CreatedAt then ID", func(t *testing.T) {
		// Same ExitTime: earlier CreatedAt first, and the later created exit is
		// the last active one absorbing the rounding remainder.
		w := Exit{ID: "a", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExitTime: t1, CreatedAt: t1}
		z := Exit{ID: "z", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExitTime: t1, CreatedAt: t2}
		got, err := RecalculateEntryExits(entry, []Exit{z, w})
		if err != nil {
			t.Fatalf("RecalculateEntryExits() error = %v", err)
		}
		if got[0].ID != "a" || got[1].ID != "z" {
			t.Fatalf("order = %s, %s; want a, z", got[0].ID, got[1].ID)
		}
		// Partial closed 2/3: fees 0.033333 on w, 0.033334 on z.
		if got[0].RealizedPnL.String() != "9.966667" || got[1].RealizedPnL.String() != "9.966666" {
			t.Errorf("PnLs = %s, %s; want 9.966667, 9.966666", got[0].RealizedPnL, got[1].RealizedPnL)
		}
	})

	t.Run("deleted exits ignored", func(t *testing.T) {
		a := Exit{ID: "a", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExitTime: t1, CreatedAt: t1}
		del := Exit{ID: "d", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExitTime: t2, CreatedAt: t2, DeletedAt: timePtr(t4)}
		got, err := RecalculateEntryExits(entry, []Exit{a, del})
		if err != nil {
			t.Fatalf("RecalculateEntryExits() error = %v", err)
		}
		if len(got) != 1 || got[0].ID != "a" {
			t.Fatalf("got = %+v, want only active exit a", got)
		}
		// Only 1 of 3 closed → fee round(0.10/3) = 0.033333.
		if got[0].RealizedPnL.String() != "9.966667" {
			t.Errorf("PnL = %s, want 9.966667", got[0].RealizedPnL)
		}
	})

	t.Run("empty exits", func(t *testing.T) {
		got, err := RecalculateEntryExits(entry, nil)
		if err != nil {
			t.Fatalf("RecalculateEntryExits() error = %v", err)
		}
		if len(got) != 0 {
			t.Errorf("len(got) = %d, want 0", len(got))
		}
	})

	t.Run("errors", func(t *testing.T) {
		foreign := Exit{ID: "x", EntryID: "other", Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExitTime: t1}
		if _, err := RecalculateEntryExits(entry, []Exit{foreign}); err == nil {
			t.Error("foreign entry exit: error = nil, want error")
		}
		badEntry := entry
		badEntry.Quantity = mustDec(t, "0")
		a := Exit{ID: "a", EntryID: "entry-1", Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExitTime: t1}
		if _, err := RecalculateEntryExits(badEntry, []Exit{a}); err == nil {
			t.Error("zero entry quantity: error = nil, want error")
		}
	})
}

func TestInferExitReason(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t0.Add(2 * time.Hour)

	longEntry := func() Entry {
		return Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "110")}
	}
	shortEntry := func() Entry {
		return Entry{ID: "e", Side: SideShort, InitialSL: decPtr(t, "105"), InitialTP: decPtr(t, "90")}
	}
	slHist := func(id string, newPrice *decimal.Decimal, at time.Time) EntrySLTPHistory {
		return EntrySLTPHistory{ID: id, EntryID: "e", Field: SLTPFieldSL, NewPrice: newPrice, ChangedAt: at, Source: SLTPHistorySourceFramework}
	}
	tpHist := func(id string, newPrice *decimal.Decimal, at time.Time) EntrySLTPHistory {
		return EntrySLTPHistory{ID: id, EntryID: "e", Field: SLTPFieldTP, NewPrice: newPrice, ChangedAt: at, Source: SLTPHistorySourceFramework}
	}

	tests := []struct {
		name    string
		entry   Entry
		history []EntrySLTPHistory
		price   string
		at      time.Time
		want    ExitReason
	}{
		{"LONG price at SL", longEntry(), nil, "95", t2, ExitReasonSL},
		{"LONG price below SL", longEntry(), nil, "90", t2, ExitReasonSL},
		{"LONG price at TP", longEntry(), nil, "110", t2, ExitReasonTP},
		{"LONG price above TP", longEntry(), nil, "120", t2, ExitReasonTP},
		{"LONG price between levels", longEntry(), nil, "100", t2, ExitReasonUnknown},
		{"SHORT price at SL", shortEntry(), nil, "105", t2, ExitReasonSL},
		{"SHORT price above SL", shortEntry(), nil, "120", t2, ExitReasonSL},
		{"SHORT price at TP", shortEntry(), nil, "90", t2, ExitReasonTP},
		{"SHORT price below TP", shortEntry(), nil, "80", t2, ExitReasonTP},
		{"SHORT price between levels", shortEntry(), nil, "100", t2, ExitReasonUnknown},

		// Mis-oriented / overlapping levels: SL is tested first.
		{
			name:  "LONG both conditions true resolves SL",
			entry: Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "105"), InitialTP: decPtr(t, "95")},
			price: "100", at: t2, want: ExitReasonSL,
		},
		{
			name:  "SHORT both conditions true resolves SL",
			entry: Entry{ID: "e", Side: SideShort, InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "105")},
			price: "100", at: t2, want: ExitReasonSL,
		},
		{
			name:  "LONG mis-oriented SL above entry not touched",
			entry: Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "105"), InitialTP: decPtr(t, "110")},
			price: "106", at: t2, want: ExitReasonUnknown,
		},
		{
			name:  "LONG mis-oriented SL above entry at/below it resolves SL",
			entry: Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "105"), InitialTP: decPtr(t, "110")},
			price: "100", at: t2, want: ExitReasonSL,
		},
		{
			name:  "LONG mis-oriented TP below entry reached",
			entry: Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "90"), InitialTP: decPtr(t, "95")},
			price: "96", at: t2, want: ExitReasonTP,
		},
		{
			name:  "LONG mis-oriented TP below entry not reached",
			entry: Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "90"), InitialTP: decPtr(t, "95")},
			price: "92", at: t2, want: ExitReasonUnknown,
		},
		{
			name:  "SHORT mis-oriented SL below entry touched",
			entry: Entry{ID: "e", Side: SideShort, InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "90")},
			price: "95", at: t2, want: ExitReasonSL,
		},

		// Missing levels.
		{"only SL set LONG hit", Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "95")}, nil, "90", t2, ExitReasonSL},
		{"only SL set LONG not hit", Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "95")}, nil, "96", t2, ExitReasonUnknown},
		{"only TP set LONG hit", Entry{ID: "e", Side: SideLong, InitialTP: decPtr(t, "110")}, nil, "110", t2, ExitReasonTP},
		{"only TP set SHORT hit", Entry{ID: "e", Side: SideShort, InitialTP: decPtr(t, "90")}, nil, "85", t2, ExitReasonTP},
		{"only TP set SHORT not hit", Entry{ID: "e", Side: SideShort, InitialTP: decPtr(t, "90")}, nil, "95", t2, ExitReasonUnknown},
		{"neither level set", Entry{ID: "e", Side: SideLong}, nil, "100", t2, ExitReasonUnknown},
		{"invalid side", Entry{ID: "e", Side: Side("X"), InitialSL: decPtr(t, "95")}, nil, "90", t2, ExitReasonUnknown},

		// History as of executedAt.
		{
			name:    "history change applies at and after changed_at",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", decPtr(t, "98"), t1), tpHist("h2", decPtr(t, "105"), t1)},
			price:   "97", at: t2, want: ExitReasonSL,
		},
		{
			name:    "history TP change applies at and after changed_at",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", decPtr(t, "98"), t1), tpHist("h2", decPtr(t, "105"), t1)},
			price:   "105", at: t2, want: ExitReasonTP,
		},
		{
			name:    "history change at exact timestamp inclusive",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", decPtr(t, "98"), t1)},
			price:   "97", at: t1, want: ExitReasonSL,
		},
		{
			name:    "history before change uses initial levels",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", decPtr(t, "98"), t1), tpHist("h2", decPtr(t, "105"), t1)},
			price:   "96", at: t0, want: ExitReasonUnknown,
		},
		{
			name:    "history before change initial TP still applies",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", decPtr(t, "98"), t1), tpHist("h2", decPtr(t, "105"), t1)},
			price:   "110", at: t0, want: ExitReasonTP,
		},
		{
			name:    "history after executedAt ignored",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", decPtr(t, "92"), t2)},
			price:   "93", at: t1, want: ExitReasonSL, // initial SL 95 applies at t1
		},
		{
			name:    "history after executedAt does not apply yet",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", decPtr(t, "92"), t2)},
			price:   "93", at: t2, want: ExitReasonUnknown, // 93 > 92 and TP 110 not hit
		},
		{
			name:    "history SL cleared with nil new_price",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h1", nil, t1)},
			price:   "80", at: t2, want: ExitReasonUnknown,
		},
		{
			name:    "history TP cleared with nil new_price",
			entry:   longEntry(),
			history: []EntrySLTPHistory{tpHist("h1", nil, t1)},
			price:   "120", at: t2, want: ExitReasonUnknown,
		},
		{
			name:    "SL and TP histories are independent",
			entry:   longEntry(),
			history: []EntrySLTPHistory{tpHist("h1", decPtr(t, "105"), t1)},
			price:   "94", at: t2, want: ExitReasonSL, // initial SL 95 still applies
		},

		{
			name:    "older history row after newer input row is ignored",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("h2", decPtr(t, "92"), t2), slHist("h1", decPtr(t, "98"), t1)},
			price:   "93", at: t2, want: ExitReasonUnknown, // newer SL 92 applies, not older 98
		},

		// Equal changed_at tie-breaks.
		{
			name:    "equal timestamp larger ID wins",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("01A", decPtr(t, "90"), t1), slHist("01B", decPtr(t, "98"), t1)},
			price:   "95", at: t2, want: ExitReasonSL,
		},
		{
			name:    "equal timestamp larger ID wins regardless of input order",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("01B", decPtr(t, "98"), t1), slHist("01A", decPtr(t, "90"), t1)},
			price:   "95", at: t2, want: ExitReasonSL,
		},
		{
			name:    "equal timestamp and IDs later input wins (applied)",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("", decPtr(t, "90"), t1), slHist("", decPtr(t, "98"), t1)},
			price:   "95", at: t2, want: ExitReasonSL,
		},
		{
			name:    "equal timestamp and IDs later input wins (reversed)",
			entry:   longEntry(),
			history: []EntrySLTPHistory{slHist("", decPtr(t, "98"), t1), slHist("", decPtr(t, "90"), t1)},
			price:   "95", at: t2, want: ExitReasonUnknown,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := InferExitReason(tc.entry, tc.history, mustDec(t, tc.price), tc.at)
			if got != tc.want {
				t.Errorf("InferExitReason() = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestResolveExitReason(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	entry := Entry{ID: "e", Side: SideLong, InitialSL: decPtr(t, "95"), InitialTP: decPtr(t, "110")}
	price := mustDec(t, "90") // inference would say SL

	tests := []struct {
		name          string
		explicit      *ExitReason
		source        ReasonSource
		wantReason    ExitReason
		wantReasonSrc ReasonSource
	}{
		{"nil explicit infers", nil, "", ExitReasonSL, ReasonSourceInferred},
		{"explicit defaults to EXPLICIT", exitReasonPtr(ExitReasonTP), "", ExitReasonTP, ReasonSourceExplicit},
		{"explicit with EXPLICIT source", exitReasonPtr(ExitReasonTP), ReasonSourceExplicit, ExitReasonTP, ReasonSourceExplicit},
		{"explicit with BROKER source", exitReasonPtr(ExitReasonSL), ReasonSourceBroker, ExitReasonSL, ReasonSourceBroker},
		{"explicit with MANUAL source", exitReasonPtr(ExitReasonManual), ReasonSourceManual, ExitReasonManual, ReasonSourceManual},
		{"explicit with INFERRED source defaults to EXPLICIT", exitReasonPtr(ExitReasonUnknown), ReasonSourceInferred, ExitReasonUnknown, ReasonSourceExplicit},
		{"explicit with unknown source defaults to EXPLICIT", exitReasonPtr(ExitReasonManual), ReasonSource("x"), ExitReasonManual, ReasonSourceExplicit},
		{"invalid explicit falls back to inference", exitReasonPtr(ExitReason("BAD")), ReasonSourceBroker, ExitReasonSL, ReasonSourceInferred},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotReason, gotSource := ResolveExitReason(entry, nil, price, t0, tc.explicit, tc.source)
			if gotReason != tc.wantReason || gotSource != tc.wantReasonSrc {
				t.Errorf("ResolveExitReason() = %s/%s, want %s/%s", gotReason, gotSource, tc.wantReason, tc.wantReasonSrc)
			}
		})
	}
}
