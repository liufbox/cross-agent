package team

import "testing"

func TestProjectRoleAndAttention(t *testing.T) {
	cases := []struct {
		raw                  string
		main                 bool
		wantRole, wantSource string
	}{
		{"", false, "待分配", "unassigned"},
		{" \t", false, "待分配", "unassigned"},
		{" 待分配 ", false, "待分配", "unassigned"},
		{"", true, "项目协调与任务分配", "main_default"},
		{"待分配", true, "项目协调与任务分配", "main_default"},
		{"Lead Engineer", true, "Lead Engineer", "explicit"},
		{"  Lead  Engineer ", false, "  Lead  Engineer ", "explicit"},
	}
	for _, tc := range cases {
		role, source := projectRole(tc.raw, tc.main)
		if role != tc.wantRole || source != tc.wantSource {
			t.Errorf("projectRole(%q, %t) = %q, %q; want %q, %q", tc.raw, tc.main, role, source, tc.wantRole, tc.wantSource)
		}
	}
	for _, tc := range []struct {
		raw     string
		main    bool
		at, now int64
		want    bool
	}{
		{"", false, 0, 100, true},
		{"待分配", false, 100, 100 + 24*60*60 - 1, false},
		{"待分配", false, 100, 100 + 24*60*60, true},
		{"待分配", true, 0, 100, false},
		{"Implementation", false, 0, 100, false},
	} {
		if got := roleNeedsAttention(tc.raw, tc.main, tc.at, tc.now); got != tc.want {
			t.Errorf("roleNeedsAttention(%q,%t,%d,%d) = %t, want %t", tc.raw, tc.main, tc.at, tc.now, got, tc.want)
		}
	}
}
