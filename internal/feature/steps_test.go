package feature_test

import (
	"os"
	"testing"

	"github.com/seanturner026/f/internal/feature"
)

func TestSteps(t *testing.T) {
	t.Parallel()
	l := feature.NewLayout(t.TempDir())
	if err := os.MkdirAll(feature.Dir(l, "feat"), 0o755); err != nil {
		t.Fatal(err)
	}
	add := func(cmd string) feature.Step {
		var st feature.Step
		if _, err := feature.UpdateSteps(l, "feat", func(s *feature.Steps) error {
			st = s.Add("sparse", cmd, "")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}

	a, b := add("kubectl get pods"), add("kubectl rollout restart deploy/x")
	if a.ID != 1 || b.ID != 2 {
		t.Fatalf("ids = %d, %d", a.ID, b.ID)
	}
	s, _ := feature.UpdateSteps(l, "feat", func(s *feature.Steps) error {
		s.Get(1).Finish(feature.StepRun{Exit: 1})
		s.Get(2).Edit("kubectl rollout restart deploy/y")
		return nil
	})
	if got := s.Get(1).Status; got != feature.StepFailed {
		t.Errorf("exit 1: status %q", got)
	}
	if st := s.Get(2); st.EditedFrom != b.Cmd || !st.Status.Open() {
		t.Errorf("edited step = %+v", st)
	}
	s, _ = feature.UpdateSteps(l, "feat", func(s *feature.Steps) error { s.Get(2).Edit(b.Cmd); return nil })
	if st := s.Get(2); st.EditedFrom != "" {
		t.Errorf("edited back: EditedFrom = %q", st.EditedFrom)
	}

	if err := feature.ClearSteps(l, "feat"); err != nil {
		t.Fatal(err)
	}
	if c := add("aws sts get-caller-identity"); c.ID != 3 {
		t.Errorf("after clear: id %d, want 3 (ids never reused)", c.ID)
	}
}
