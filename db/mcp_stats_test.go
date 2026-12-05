// Ported from AntiFox (AGPL-3.0), db/mcp_stats.go

package db

import "testing"

func TestMCPStatsRecordAndAggregate(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		SkipPGUnavailable(t, err)
	}
	clean := func() { d.Exec(`DELETE FROM mcp_stats WHERE server_name LIKE 't-mcpstats-%'`) }
	clean()
	t.Cleanup(func() { clean(); d.Close() })

	d.RecordMCPInvocation("t-mcpstats-a", "read", "planner")
	d.RecordMCPInvocation("t-mcpstats-a", "read", "planner")
	d.RecordMCPInvocation("t-mcpstats-a", "write", "worker")
	d.RecordMCPInvocation("t-mcpstats-b", "read", "")
	d.RecordMCPInvocation("", "read", "x") // ignored
	d.RecordMCPInvocation("t-mcpstats-a", "", "x")

	stats, err := d.MCPStats()
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]*MCPStat{}
	for _, s := range stats {
		by[s.ServerName] = s
	}
	a := by["t-mcpstats-a"]
	if a == nil || a.Calls != 3 || a.ByTool["read"] != 2 || a.ByTool["write"] != 1 ||
		a.ByAgent["planner"] != 2 || a.ByAgent["worker"] != 1 || a.LastAt == nil {
		t.Fatalf("server a = %+v", a)
	}
	b := by["t-mcpstats-b"]
	if b == nil || b.Calls != 1 || len(b.ByAgent) != 0 {
		t.Fatalf("server b = %+v", b)
	}
	if _, ok := by[""]; ok {
		t.Fatal("empty server recorded")
	}
}
