package mpc

import "testing"

// BenchmarkComputeBaselines193 measures the counter-factual baselines a
// replan publishes beside its plan, on the planner's default grid.
func BenchmarkComputeBaselines193(b *testing.B) {
	slots := resolutionBenchSlots()
	p := resolutionBenchParams()
	p.Mode = ModeArbitrage
	p.SoCLevels, p.ActionLevels = 201, 401

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if bl := ComputeBaselines(slots, p); bl.SelfConsumptionOre == 0 {
			b.Fatal("no self-consumption baseline")
		}
	}
}
