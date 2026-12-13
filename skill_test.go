package sijill

import (
	"regexp"
	"strings"
	"testing"
)

// SKILL.md must name every view memory_query can read, so it cannot fall
// behind the schema unnoticed.
func TestSkillCoversViews(t *testing.T) {
	ddl, err := Schemas.ReadFile(SQLiteDDLPath)
	if err != nil {
		t.Fatal(err)
	}
	views := regexp.MustCompile(`(?m)^CREATE VIEW (\w+)`).FindAllStringSubmatch(string(ddl), -1)
	if len(views) == 0 {
		t.Fatal("no views found in sqlite.sql")
	}
	for _, v := range views {
		if !strings.Contains(Skill, "`"+v[1]+"`") {
			t.Errorf("SKILL.md does not describe view %s", v[1])
		}
	}
	for _, cmd := range []string{"sijill describe", "sijill search", "sijill read", "sijill query"} {
		if !strings.Contains(Skill, cmd) {
			t.Errorf("SKILL.md does not describe %q", cmd)
		}
	}
}
