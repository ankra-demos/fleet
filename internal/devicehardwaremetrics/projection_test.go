package devicehardwaremetrics

import (
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func fixture() (time.Time, Policy, Snapshot, Reading) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	e := Evidence{Revision: "revision-1", ObservedAt: now}
	since := now.Add(-time.Hour)
	snapshot := Snapshot{Evidence: e, Complete: true, Bindings: []Binding{{
		Device:  Device{Name: "server-1", UID: "device-1", Evidence: e, OwnershipID: "owner-1", OwnedSince: since},
		Project: Project{AuthorityID: "milo-example", Name: "project-a", UID: "project-uid-a", Evidence: e},
		Mapping: Mapping{Evidence: e, DeviceUID: "device-1", PhysicalID: "physical-1", TargetID: "target-1", ValidSince: since,
			Sensors: []Sensor{{Family: FanFamily, Component: 1}, {Family: TemperatureFamily, Component: 2}}},
	}}}
	value := 1200.0
	r := Reading{DeviceUID: "device-1", OwnershipID: "owner-1", MappingRevision: "revision-1", ProjectUID: "project-uid-a", ProjectAuthority: "milo-example",
		Sensor: Sensor{Family: FanFamily, Component: 1}, Value: &value, ObservedAt: now.Add(-time.Second)}
	return now, Policy{MaxAuthorityAge: time.Minute, MaxSampleAge: 2 * time.Minute}, snapshot, r
}

func TestExactOutputContract(t *testing.T) {
	now, p, s, r := fixture()
	r.Labels = map[string]string{ProjectLabel: "victim", "project_uid": "forged", "device_uid": "forged", "component": "secret", "serial": "secret", "instance": "private-address"}
	got, err := ProjectReadings(now, p, s, []Reading{r})
	want := map[string]string{ProjectLabel: "project-a", "project_uid": "project-uid-a", "project_authority": "milo-example", "device": "server-1", "device_uid": "device-1", "component": "1", "visibility": "inventory_owner"}
	if err != nil || len(got) != 1 {
		t.Fatalf("projection: %v %v", got, err)
	}
	if got[0].Name != "datum_fleet_device_hardware_fan_speed_rpm" || !reflect.DeepEqual(got[0].Labels, want) || got[0].Value != *r.Value || !got[0].Timestamp.Equal(r.ObservedAt) {
		t.Fatalf("output: %#v", got[0])
	}
	got[0].Labels[ProjectLabel] = "mutated"
	if s.Bindings[0].Project.Name != "project-a" || r.Labels[ProjectLabel] != "victim" {
		t.Fatal("mutated inputs")
	}
}

func TestAuthorityFailsClosed(t *testing.T) {
	cases := map[string]func(*Snapshot){
		"incomplete":                func(s *Snapshot) { s.Complete = false },
		"missing snapshot revision": func(s *Snapshot) { s.Evidence.Revision = "" },
		"missing snapshot time":     func(s *Snapshot) { s.Evidence.ObservedAt = time.Time{} },
		"future snapshot":           func(s *Snapshot) { s.Evidence.ObservedAt = s.Evidence.ObservedAt.Add(time.Second) },
		"stale snapshot":            func(s *Snapshot) { s.Evidence.ObservedAt = s.Evidence.ObservedAt.Add(-time.Minute) },
		"assembly predates records": func(s *Snapshot) { s.Evidence.ObservedAt = s.Evidence.ObservedAt.Add(-time.Second) },
		"device deleting":           func(s *Snapshot) { s.Bindings[0].Device.Deleting = true },
		"project deleting":          func(s *Snapshot) { s.Bindings[0].Project.Deleting = true },
		"missing device UID":        func(s *Snapshot) { s.Bindings[0].Device.UID = "" },
		"unsafe device name":        func(s *Snapshot) { s.Bindings[0].Device.Name = "server\nserial=secret" },
		"missing ownership":         func(s *Snapshot) { s.Bindings[0].Device.OwnershipID = "" },
		"missing ownership start":   func(s *Snapshot) { s.Bindings[0].Device.OwnedSince = time.Time{} },
		"future ownership":          func(s *Snapshot) { s.Bindings[0].Device.OwnedSince = s.Evidence.ObservedAt.Add(time.Second) },
		"missing project UID":       func(s *Snapshot) { s.Bindings[0].Project.UID = "" },
		"missing project authority": func(s *Snapshot) { s.Bindings[0].Project.AuthorityID = "" },
		"missing route":             func(s *Snapshot) { s.Bindings[0].Project.Name = "" },
		"unsafe project UID":        func(s *Snapshot) { s.Bindings[0].Project.UID = "x\x00y" },
		"missing mapping":           func(s *Snapshot) { s.Bindings[0].Mapping = Mapping{} },
		"wrong mapping device":      func(s *Snapshot) { s.Bindings[0].Mapping.DeviceUID = "other" },
		"missing physical identity": func(s *Snapshot) { s.Bindings[0].Mapping.PhysicalID = "" },
		"missing target":            func(s *Snapshot) { s.Bindings[0].Mapping.TargetID = "" },
		"no qualified sensors":      func(s *Snapshot) { s.Bindings[0].Mapping.Sensors = nil },
		"unknown qualified family":  func(s *Snapshot) { s.Bindings[0].Mapping.Sensors[0].Family = "power" },
		"unbounded component":       func(s *Snapshot) { s.Bindings[0].Mapping.Sensors[0].Component = MaxComponent + 1 },
		"duplicate sensor mapping": func(s *Snapshot) {
			s.Bindings[0].Mapping.Sensors = append(s.Bindings[0].Mapping.Sensors, s.Bindings[0].Mapping.Sensors[0])
		},
		"duplicate device": func(s *Snapshot) { s.Bindings = append(s.Bindings, s.Bindings[0]) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			now, p, s, r := fixture()
			mutate(&s)
			got, err := ProjectReadings(now, p, s, []Reading{r})
			if !errors.Is(err, ErrAuthorityUnavailable) || len(got) != 0 {
				t.Fatalf("unsafe output: %v %v", got, err)
			}
		})
	}
	for _, record := range []string{"device", "project", "mapping"} {
		for _, failure := range []string{"missing revision", "missing time", "stale", "future"} {
			t.Run(record+"/"+failure, func(t *testing.T) {
				now, p, s, r := fixture()
				b := &s.Bindings[0]
				e := map[string]*Evidence{"device": &b.Device.Evidence, "project": &b.Project.Evidence, "mapping": &b.Mapping.Evidence}[record]
				switch failure {
				case "missing revision":
					e.Revision = ""
				case "missing time":
					e.ObservedAt = time.Time{}
				case "stale":
					e.ObservedAt = now.Add(-p.MaxAuthorityAge)
				case "future":
					e.ObservedAt = now.Add(time.Second)
				}
				got, err := ProjectReadings(now, p, s, []Reading{r})
				if err == nil || len(got) != 0 {
					t.Fatalf("unsafe output: %v %v", got, err)
				}
			})
		}
	}
}

func TestInvalidSamplesAreOmitted(t *testing.T) {
	cases := map[string]func(*Reading){
		"unknown device":            func(r *Reading) { r.DeviceUID = "unknown" },
		"missing project UID":       func(r *Reading) { r.ProjectUID = "" },
		"missing project authority": func(r *Reading) { r.ProjectAuthority = "" },
		"old owner":                 func(r *Reading) { r.OwnershipID = "old" },
		"old mapping":               func(r *Reading) { r.MappingRevision = "old" },
		"missing":                   func(r *Reading) { r.Value = nil },
		"NaN":                       func(r *Reading) { v := math.NaN(); r.Value = &v },
		"positive infinity":         func(r *Reading) { v := math.Inf(1); r.Value = &v },
		"negative infinity":         func(r *Reading) { v := math.Inf(-1); r.Value = &v },
		"negative rpm":              func(r *Reading) { v := -1.0; r.Value = &v },
		"unqualified sensor":        func(r *Reading) { r.Sensor.Component = 3 },
		"power":                     func(r *Reading) { r.Sensor.Family = "idrac_power_consumed_watts" },
		"missing timestamp":         func(r *Reading) { r.ObservedAt = time.Time{} },
		"future":                    func(r *Reading) { r.ObservedAt = r.ObservedAt.Add(2 * time.Second) },
		"stale boundary":            func(r *Reading) { r.ObservedAt = r.ObservedAt.Add(-2*time.Minute + time.Second) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			now, p, s, r := fixture()
			mutate(&r)
			got, err := ProjectReadings(now, p, s, []Reading{r})
			if err != nil || len(got) != 0 {
				t.Fatalf("unsafe output: %v %v", got, err)
			}
		})
	}
	for _, record := range []string{"device", "project", "mapping"} {
		t.Run("sample after "+record, func(t *testing.T) {
			now, p, s, r := fixture()
			b := &s.Bindings[0]
			e := map[string]*Evidence{"device": &b.Device.Evidence, "project": &b.Project.Evidence, "mapping": &b.Mapping.Evidence}[record]
			e.ObservedAt = r.ObservedAt.Add(-time.Nanosecond)
			got, err := ProjectReadings(now, p, s, []Reading{r})
			if err != nil || len(got) != 0 {
				t.Fatalf("unsafe output: %v %v", got, err)
			}
		})
	}
}

func TestDuplicateReadingsRejectWholeBatch(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		now, p, s, r := fixture()
		duplicate := r
		if invalid {
			duplicate.Value = nil
			duplicate.OwnershipID = "old"
		}
		got, err := ProjectReadings(now, p, s, []Reading{r, duplicate})
		if !errors.Is(err, ErrDuplicateReading) || len(got) != 0 {
			t.Fatalf("duplicates: %v %v", got, err)
		}
	}
}

func secondBinding(s Snapshot) Binding {
	b := s.Bindings[0]
	b.Device.UID = "device-2"
	b.Device.Name = "server-2"
	b.Mapping.DeviceUID = "device-2"
	b.Mapping.PhysicalID = "physical-2"
	b.Mapping.TargetID = "target-2"
	return b
}

func TestAmbiguousAuthorityRejectsWholeBatch(t *testing.T) {
	for _, conflict := range []string{"physical", "target", "device name", "route UID", "route authority", "UID route"} {
		t.Run(conflict, func(t *testing.T) {
			now, p, s, r := fixture()
			b := secondBinding(s)
			switch conflict {
			case "physical":
				b.Mapping.PhysicalID = s.Bindings[0].Mapping.PhysicalID
			case "target":
				b.Mapping.TargetID = s.Bindings[0].Mapping.TargetID
			case "device name":
				b.Device.Name = s.Bindings[0].Device.Name
			case "route UID":
				b.Project.UID = "other"
			case "route authority":
				b.Project.AuthorityID = "other"
			case "UID route":
				b.Project.Name = "other"
			}
			s.Bindings = append(s.Bindings, b)
			got, err := ProjectReadings(now, p, s, []Reading{r})
			if err == nil || len(got) != 0 {
				t.Fatalf("ambiguous output: %v %v", got, err)
			}
		})
	}
}

func TestDeviceReplacementDoesNotRelabelOldReading(t *testing.T) {
	now, policy, snapshot, oldReading := fixture()
	replacement := secondBinding(snapshot)
	replacement.Device.Name = snapshot.Bindings[0].Device.Name
	snapshot.Bindings[0] = replacement
	series, err := ProjectReadings(now, policy, snapshot, []Reading{oldReading})
	if err != nil || len(series) != 0 {
		t.Fatalf("old incarnation projected: %v %v", series, err)
	}
	newReading := oldReading
	newReading.DeviceUID = replacement.Device.UID
	series, err = ProjectReadings(now, policy, snapshot, []Reading{newReading})
	if err != nil || len(series) != 1 {
		t.Fatalf("replacement projection: %v %v", series, err)
	}
	if series[0].Labels["device_uid"] != replacement.Device.UID || series[0].Labels["device"] != replacement.Device.Name {
		t.Fatalf("replacement identity: %v", series[0].Labels)
	}
}

func TestTwoDevicesAndProjects(t *testing.T) {
	for _, sameProject := range []bool{false, true} {
		now, p, s, r := fixture()
		b := secondBinding(s)
		if !sameProject {
			b.Project.Name = "project-b"
			b.Project.UID = "project-uid-b"
		}
		s.Bindings = append(s.Bindings, b)
		r2 := r
		r2.DeviceUID = b.Device.UID
		r2.ProjectUID = b.Project.UID
		got, err := ProjectReadings(now, p, s, []Reading{r, r2})
		if err != nil || len(got) != 2 || got[0].Labels[ProjectLabel] != "project-a" || got[1].Labels[ProjectLabel] != b.Project.Name {
			t.Fatalf("project isolation: %v %v", got, err)
		}
	}
}

func TestOwnershipAndMappingTransitions(t *testing.T) {
	for _, transition := range []string{"owner", "mapping"} {
		t.Run(transition, func(t *testing.T) {
			now, p, s, r := fixture()
			history, err := ProjectReadings(now, p, s, []Reading{r})
			if err != nil || len(history) != 1 {
				t.Fatal(err)
			}
			b := &s.Bindings[0]
			switch transition {
			case "owner":
				b.Device.OwnershipID = "owner-2"
				b.Device.OwnedSince = now
				b.Project.UID = "recreated-project"
			case "mapping":
				b.Mapping.Evidence.Revision = "revision-2"
				b.Mapping.ValidSince = now
			}
			got, _ := ProjectReadings(now, p, s, []Reading{r})
			if len(got) != 0 {
				t.Fatal("old reading relabeled")
			}
			r.OwnershipID = b.Device.OwnershipID
			r.ProjectUID = b.Project.UID
			r.MappingRevision = b.Mapping.Evidence.Revision
			r.ObservedAt = now
			got, _ = ProjectReadings(now, p, s, []Reading{r})
			if len(got) != 0 {
				t.Fatal("transition timestamp is ambiguous")
			}
			now = now.Add(time.Second)
			r.ObservedAt = now
			s.Evidence.ObservedAt = now
			b.Device.Evidence.ObservedAt = now
			b.Project.Evidence.ObservedAt = now
			b.Mapping.Evidence.ObservedAt = now
			got, err = ProjectReadings(now, p, s, []Reading{r})
			if err != nil || len(got) != 1 || history[0].Labels["project_uid"] != "project-uid-a" {
				t.Fatalf("new period or retained history: %v %v %v", history, got, err)
			}
		})
	}
}

func TestNumericAndFreshnessBoundaries(t *testing.T) {
	now, p, s, r := fixture()
	for _, sensor := range s.Bindings[0].Mapping.Sensors {
		for _, value := range []float64{0, 20} {
			r.Sensor = sensor
			r.Value = &value
			r.ObservedAt = now
			got, err := ProjectReadings(now, p, s, []Reading{r})
			if err != nil || len(got) != 1 || got[0].Name != outputFamily(sensor.Family) || got[0].Value != value {
				t.Fatalf("valid reading: %v %v", got, err)
			}
		}
	}
	r.Sensor = Sensor{Family: TemperatureFamily, Component: 2}
	v := -20.0
	r.Value = &v
	got, err := ProjectReadings(now, p, s, []Reading{r})
	if err != nil || len(got) != 1 {
		t.Fatal("negative temperature lost")
	}
	r.ObservedAt = now.Add(-p.MaxSampleAge + time.Nanosecond)
	got, err = ProjectReadings(now, p, s, []Reading{r})
	if err != nil || len(got) != 1 {
		t.Fatal("fresh boundary lost")
	}
	for _, policy := range []Policy{{}, {MaxAuthorityAge: time.Minute}, {MaxSampleAge: time.Minute}} {
		got, err = ProjectReadings(now, policy, s, []Reading{r})
		if err == nil || len(got) != 0 {
			t.Fatal("invalid policy")
		}
	}
	s.Bindings = nil
	got, err = ProjectReadings(now, p, s, []Reading{r})
	if err != nil || len(got) != 0 {
		t.Fatal("missing binding produced data")
	}
}

func TestConcurrentImmutableProjection(t *testing.T) {
	now, p, s, r := fixture()
	for range 16 {
		t.Run("concurrent", func(t *testing.T) {
			t.Parallel()
			got, err := ProjectReadings(now, p, s, []Reading{r})
			if err != nil || len(got) != 1 {
				t.Fatalf("projection: %v %v", got, err)
			}
		})
	}
}
func TestProjectLifetimeChangeDoesNotRelabelOldReading(t *testing.T) {
	for _, change := range []string{"UID", "authority", "route", "ownership cycle"} {
		t.Run(change, func(t *testing.T) {
			now, policy, snapshot, reading := fixture()
			history, err := ProjectReadings(now, policy, snapshot, []Reading{reading})
			if err != nil || len(history) != 1 {
				t.Fatalf("initial projection: %v %v", history, err)
			}
			b := &snapshot.Bindings[0]
			switch change {
			case "UID":
				b.Project.UID = "recreated-project"
			case "authority":
				b.Project.AuthorityID = "other-authority"
			case "route":
				b.Project.Name = "project-b"
				b.Project.UID = "project-b-uid"
			case "ownership cycle":
				b.Device.OwnershipID = "owner-a-returned"
			}
			got, err := ProjectReadings(now, policy, snapshot, []Reading{reading})
			if err != nil || len(got) != 0 {
				t.Fatalf("old identity relabeled: %v %v", got, err)
			}
			if history[0].Labels["project_uid"] != "project-uid-a" || history[0].Labels["project_authority"] != "milo-example" {
				t.Fatal("retained history changed")
			}
		})
	}
}

func TestConflictingProjectEvidenceRejectsWholeBatch(t *testing.T) {
	now, policy, snapshot, reading := fixture()
	other := secondBinding(snapshot)
	other.Project.Evidence.Revision = "different-project-version"
	snapshot.Bindings = append(snapshot.Bindings, other)
	series, err := ProjectReadings(now, policy, snapshot, []Reading{reading})
	if !errors.Is(err, ErrAuthorityUnavailable) || len(series) != 0 {
		t.Fatalf("incoherent Project identity accepted: %v %v", series, err)
	}
}
