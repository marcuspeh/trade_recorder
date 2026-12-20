package core

import "testing"

type validatable interface {
	Valid() bool
}

func assertValidValue(t *testing.T, got validatable, want bool) {
	t.Helper()
	if got.Valid() != want {
		t.Errorf("%T(%q).Valid() = %v, want %v", got, got, got.Valid(), want)
	}
}

func TestEnumValidation(t *testing.T) {
	t.Run("Side", func(t *testing.T) {
		assertValidValue(t, SideLong, true)
		assertValidValue(t, SideShort, true)
		assertValidValue(t, Side("long"), false)
		assertValidValue(t, Side(""), false)
	})

	t.Run("Mode", func(t *testing.T) {
		assertValidValue(t, ModeLive, true)
		assertValidValue(t, ModeBacktest, true)
		assertValidValue(t, Mode("manual"), false)
		assertValidValue(t, Mode(""), false)
	})

	t.Run("EntryStatus", func(t *testing.T) {
		assertValidValue(t, EntryStatusOpen, true)
		assertValidValue(t, EntryStatusPartiallyClosed, true)
		assertValidValue(t, EntryStatusClosed, true)
		assertValidValue(t, EntryStatus("open"), false)
	})

	t.Run("Source", func(t *testing.T) {
		assertValidValue(t, SourceLive, true)
		assertValidValue(t, SourceBacktest, true)
		assertValidValue(t, SourceManual, true)
		assertValidValue(t, Source("broker"), false)
	})

	t.Run("ExitReason", func(t *testing.T) {
		assertValidValue(t, ExitReasonSL, true)
		assertValidValue(t, ExitReasonTP, true)
		assertValidValue(t, ExitReasonManual, true)
		assertValidValue(t, ExitReasonUnknown, true)
		assertValidValue(t, ExitReason(""), false)
	})

	t.Run("ReasonSource", func(t *testing.T) {
		assertValidValue(t, ReasonSourceInferred, true)
		assertValidValue(t, ReasonSourceExplicit, true)
		assertValidValue(t, ReasonSourceBroker, true)
		assertValidValue(t, ReasonSourceManual, true)
		assertValidValue(t, ReasonSource("inferred"), false)
	})

	t.Run("CashFlowType", func(t *testing.T) {
		assertValidValue(t, CashFlowDeposit, true)
		assertValidValue(t, CashFlowWithdrawal, true)
		assertValidValue(t, CashFlowDividend, true)
		assertValidValue(t, CashFlowAdjustment, true)
		assertValidValue(t, CashFlowType("FEE"), false)
	})

	t.Run("Actor", func(t *testing.T) {
		assertValidValue(t, ActorAPI, true)
		assertValidValue(t, ActorUI, true)
		assertValidValue(t, ActorFramework, true)
		assertValidValue(t, Actor(""), false)
	})

	t.Run("AuditAction", func(t *testing.T) {
		assertValidValue(t, AuditActionCreate, true)
		assertValidValue(t, AuditActionUpdate, true)
		assertValidValue(t, AuditActionDelete, true)
		assertValidValue(t, AuditAction("PATCH"), false)
	})

	t.Run("SLTPField", func(t *testing.T) {
		assertValidValue(t, SLTPFieldSL, true)
		assertValidValue(t, SLTPFieldTP, true)
		assertValidValue(t, SLTPField("sl"), false)
	})

	t.Run("SLTPHistorySource", func(t *testing.T) {
		assertValidValue(t, SLTPHistorySourceFramework, true)
		assertValidValue(t, SLTPHistorySourceUser, true)
		assertValidValue(t, SLTPHistorySource("live"), false)
	})
}

func TestCashFlowIsExternal(t *testing.T) {
	tests := []struct {
		typ  CashFlowType
		want bool
	}{
		{CashFlowDeposit, true},
		{CashFlowWithdrawal, true},
		{CashFlowDividend, false},
		{CashFlowAdjustment, false},
	}
	for _, tc := range tests {
		c := CashFlow{Type: tc.typ}
		if got := c.IsExternal(); got != tc.want {
			t.Errorf("CashFlow{Type: %q}.IsExternal() = %v, want %v", tc.typ, got, tc.want)
		}
	}
}

func TestDateValid(t *testing.T) {
	valid := []Date{"2026-12-18", "2024-02-29", "1999-01-01"}
	for _, d := range valid {
		if !d.Valid() {
			t.Errorf("Date(%q).Valid() = false, want true", d)
		}
	}
	invalid := []Date{
		"",
		"2026-12-18T00:00:00Z",
		"2026-1-2",
		"2026/01/02",
		"2026-02-30",
		"2025-02-29",
		"2026-13-01",
		"not-a-date",
	}
	for _, d := range invalid {
		if d.Valid() {
			t.Errorf("Date(%q).Valid() = true, want false", d)
		}
	}
}
