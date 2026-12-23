package ecuaxes

import (
	"testing"

	symbol "github.com/roffe/ecusymbol"
)

func TestTorqueCalNomCorrMapAxesRegistered(t *testing.T) {
	ax := symbol.GetInfo(symbol.ECU_T7, "TorqueCal.M_NomCorrMap")
	if ax.X != "TorqueCal.m_AirXSP" {
		t.Errorf("X = %q, want %q", ax.X, "TorqueCal.m_AirXSP")
	}
	if ax.Y != "TorqueCal.n_EngYSP" {
		t.Errorf("Y = %q, want %q", ax.Y, "TorqueCal.n_EngYSP")
	}
	if ax.Z != "TorqueCal.M_NomCorrMap" {
		t.Errorf("Z = %q, want %q", ax.Z, "TorqueCal.M_NomCorrMap")
	}
	if ax.XDescription != "mg/c" || ax.YDescription != "rpm" || ax.ZDescription != "Nm" {
		t.Errorf("descriptions = (%q, %q, %q), want (mg/c, rpm, Nm)", ax.XDescription, ax.YDescription, ax.ZDescription)
	}

	col := symbol.GetAxisCollection(symbol.ECU_T7)
	got, ok := col["TorqueCal.M_NomCorrMap"]
	if !ok {
		t.Fatalf("TorqueCal.M_NomCorrMap missing from T7 axis collection")
	}
	if got != ax {
		t.Errorf("collection entry %+v != GetInfo %+v", got, ax)
	}
}
