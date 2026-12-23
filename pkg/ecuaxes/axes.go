// Package ecuaxes supplements github.com/roffe/ecusymbol's built-in axis
// tables with firmware-verified map definitions that are missing upstream.
package ecuaxes

import symbol "github.com/roffe/ecusymbol"

// extraT7Axes defines Trionic 7 maps missing from ecusymbol's axisT7 table.
// Entries are only registered when absent so future upstream ecusymbol updates
// take precedence automatically.
var extraT7Axes = map[string]symbol.Axis{
	// Verified from EU0DF25O disassembly (0x0001B428..0x0001B450): 2D lookup
	// via 0x00050972 using TorqueCal.n_EngYSP (16 rows, rpm) and
	// TorqueCal.m_AirXSP (18 cols, mg/c), matching TorqueCal.M_NominalMap.
	"TorqueCal.M_NomCorrMap": {
		X:            "TorqueCal.m_AirXSP",
		Y:            "TorqueCal.n_EngYSP",
		Z:            "TorqueCal.M_NomCorrMap",
		XDescription: "mg/c",
		YDescription: "rpm",
		ZDescription: "Nm",
		XFrom:        "MAF.m_AirInlet",
		YFrom:        "ActualIn.n_Engine",
	},
}

func init() {
	registerExtraAxes()
}

func registerExtraAxes() {
	t7 := symbol.GetAxisCollection(symbol.ECU_T7)
	if t7 == nil {
		return
	}
	for name, ax := range extraT7Axes {
		if _, exists := t7[name]; !exists {
			t7[name] = ax
		}
	}
}
