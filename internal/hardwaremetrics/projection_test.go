package hardwaremetrics

import (
	"math"
	"reflect"
	"testing"
	"time"
)

func fixture() (time.Time, Policy, AuthoritySnapshot, Reading) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	policy := Policy{ScrapeInterval: 2 * time.Minute, MaxSampleAge: 3 * time.Minute, MaxAuthorityAge: time.Minute}
	authority := AuthoritySnapshot{ObservedAt: now, Revision: "snapshot-1", Complete: true, Bindings: []Binding{{
		DeviceUID: "device-1", CapacityUID: "capacity-1", AllocationUID: "allocation-1", MachineUID: "machine-1",
		Namespace: "default", MachineName: "server", Project: Project{AuthorityID: "milo-staging", Name: "tenant-a", UID: "project-a"},
		HolderUID: "allocation-1", ActivatedAt: now.Add(-10 * time.Minute), Active: true,
	}}}
	value := 1000.0
	reading := Reading{DeviceUID: "device-1", Name: "idrac_sensors_fan_speed", Component: 1, Value: &value, ObservedAt: now.Add(-time.Second)}
	return now, policy, authority, reading
}

func TestProjectionDropsAllSourceLabels(t *testing.T) {
	now, policy, authority, reading := fixture()
	reading.Labels = map[string]string{ProjectLabel: "victim", "serial": "secret", "instance": "private-bmc", "hostname": "private", "allocation_uid": "forged", "firmware": "private"}
	series, err := ProjectReadings(now, policy, authority, []Reading{reading})
	if err != nil || len(series) != 1 {
		t.Fatalf("projection = %v, %v", series, err)
	}
	want := map[string]string{ProjectLabel: "tenant-a", "project_uid": "project-a", "project_authority": "milo-staging",
		"allocation_uid": "allocation-1", "machine_uid": "machine-1", "namespace": "default", "machine": "server", "component": "1"}
	if !reflect.DeepEqual(series[0].Labels, want) || series[0].Value != *reading.Value || !series[0].Timestamp.Equal(reading.ObservedAt) {
		t.Fatalf("unexpected projection: %#v", series[0])
	}
	series[0].Labels[ProjectLabel] = "changed"
	if authority.Bindings[0].Project.Name != "tenant-a" || reading.Labels[ProjectLabel] != "victim" {
		t.Fatal("projection mutated input")
	}
}

func TestProjectionFailsClosed(t *testing.T) {
	tests := map[string]func(*Policy, *AuthoritySnapshot, *Reading){
		"incomplete snapshot": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Complete = false },
		"no revision":         func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Revision = "" },
		"stale authority": func(policy *Policy, authority *AuthoritySnapshot, _ *Reading) {
			authority.ObservedAt = authority.ObservedAt.Add(-policy.MaxAuthorityAge)
		},
		"future authority": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) {
			authority.ObservedAt = authority.ObservedAt.Add(time.Second)
		},
		"zero authority time": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.ObservedAt = time.Time{} },
		"invalid policy":      func(policy *Policy, _ *AuthoritySnapshot, _ *Reading) { policy.ScrapeInterval = 0 },
		"no binding":          func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Bindings = nil },
		"duplicate binding": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) {
			authority.Bindings = append(authority.Bindings, authority.Bindings[0])
		},
		"conflicting binding": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) {
			other := authority.Bindings[0]
			other.Project.Name = "tenant-b"
			authority.Bindings = append(authority.Bindings, other)
		},
		"inactive":  func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Bindings[0].Active = false },
		"releasing": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Bindings[0].Releasing = true },
		"wrong holder": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) {
			authority.Bindings[0].HolderUID = "allocation-2"
		},
		"no activation": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) {
			authority.Bindings[0].ActivatedAt = time.Time{}
		},
		"guard window": func(_ *Policy, authority *AuthoritySnapshot, reading *Reading) {
			authority.Bindings[0].ActivatedAt = reading.ObservedAt.Add(-time.Minute)
		},
		"no project lifetime": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Bindings[0].Project.UID = "" },
		"no capacity":         func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Bindings[0].CapacityUID = "" },
		"no machine":          func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) { authority.Bindings[0].MachineUID = "" },
		"unknown device":      func(_ *Policy, _ *AuthoritySnapshot, reading *Reading) { reading.DeviceUID = "unknown" },
		"stale sample": func(policy *Policy, authority *AuthoritySnapshot, reading *Reading) {
			reading.ObservedAt = authority.ObservedAt.Add(-policy.MaxSampleAge)
		},
		"future sample": func(_ *Policy, authority *AuthoritySnapshot, reading *Reading) {
			reading.ObservedAt = authority.ObservedAt.Add(time.Second)
		},
		"sample newer than authority": func(_ *Policy, authority *AuthoritySnapshot, _ *Reading) {
			authority.ObservedAt = authority.ObservedAt.Add(-2 * time.Second)
		},
		"missing value":     func(_ *Policy, _ *AuthoritySnapshot, reading *Reading) { reading.Value = nil },
		"nan":               func(_ *Policy, _ *AuthoritySnapshot, reading *Reading) { value := math.NaN(); reading.Value = &value },
		"infinity":          func(_ *Policy, _ *AuthoritySnapshot, reading *Reading) { value := math.Inf(1); reading.Value = &value },
		"negative rpm":      func(_ *Policy, _ *AuthoritySnapshot, reading *Reading) { value := -1.0; reading.Value = &value },
		"unknown family":    func(_ *Policy, _ *AuthoritySnapshot, reading *Reading) { reading.Name = "idrac_system_info" },
		"unqualified power": func(_ *Policy, _ *AuthoritySnapshot, reading *Reading) { reading.Name = "idrac_power_consumed_watts" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			now, policy, authority, reading := fixture()
			mutate(&policy, &authority, &reading)
			series, _ := ProjectReadings(now, policy, authority, []Reading{reading})
			if len(series) != 0 {
				t.Fatalf("unsafe projection: %v", series)
			}
		})
	}
}

func TestReleaseReallocationDoesNotRelabelHistory(t *testing.T) {
	now, policy, authority, reading := fixture()
	history, err := ProjectReadings(now, policy, authority, []Reading{reading})
	if err != nil || len(history) != 1 {
		t.Fatalf("initial projection: %v %v", history, err)
	}
	authority.Bindings[0].Releasing = true
	if series, _ := ProjectReadings(now, policy, authority, []Reading{reading}); len(series) != 0 {
		t.Fatal("release leaked samples")
	}
	authority.Bindings[0].Releasing = false
	authority.Bindings[0].AllocationUID = "allocation-2"
	authority.Bindings[0].HolderUID = "allocation-2"
	authority.Bindings[0].MachineUID = "machine-2"
	authority.Bindings[0].Project = Project{AuthorityID: "milo-staging", Name: "tenant-b", UID: "project-b"}
	authority.Bindings[0].ActivatedAt = now
	if series, _ := ProjectReadings(now, policy, authority, []Reading{reading}); len(series) != 0 {
		t.Fatal("old sample reattributed")
	}
	now = now.Add(policy.ScrapeInterval)
	authority.ObservedAt = now
	reading.ObservedAt = now
	series, err := ProjectReadings(now, policy, authority, []Reading{reading})
	if err != nil || len(series) != 1 || series[0].Labels[ProjectLabel] != "tenant-b" || history[0].Labels[ProjectLabel] != "tenant-a" {
		t.Fatalf("reallocation changed ownership: %v %v %v", history, series, err)
	}
}

func TestNumericZeroIsNotMissing(t *testing.T) {
	now, policy, authority, reading := fixture()
	zero := 0.0
	reading.Value = &zero
	for _, name := range []string{"idrac_sensors_fan_speed", "idrac_sensors_temperature"} {
		reading.Name = name
		series, err := ProjectReadings(now, policy, authority, []Reading{reading})
		if err != nil || len(series) != 1 || series[0].Value != 0 {
			t.Fatalf("numeric zero lost: %v %v", series, err)
		}
	}
}

func TestDuplicateReadingsRejectBatch(t *testing.T) {
	now, policy, authority, reading := fixture()
	series, err := ProjectReadings(now, policy, authority, []Reading{reading, reading})
	if err == nil || len(series) != 0 {
		t.Fatalf("duplicate output: %v %v", series, err)
	}
}

func TestConflictingCrossDeviceBindings(t *testing.T) {
	for _, conflict := range []string{"allocation", "machine"} {
		t.Run(conflict, func(t *testing.T) {
			now, policy, authority, reading := fixture()
			other := authority.Bindings[0]
			other.DeviceUID = "device-2"
			other.CapacityUID = "capacity-2"
			if conflict == "allocation" {
				other.MachineUID = "machine-2"
			} else {
				other.AllocationUID = "allocation-2"
				other.HolderUID = "allocation-2"
			}
			authority.Bindings = append(authority.Bindings, other)
			series, _ := ProjectReadings(now, policy, authority, []Reading{reading})
			if len(series) != 0 {
				t.Fatal("ambiguous cross-device binding accepted")
			}
		})
	}
}

func TestConflictingDeviceBindingsAcrossProjects(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		now, policy, authority, reading := fixture()
		other := authority.Bindings[0]
		other.CapacityUID = "capacity-2"
		other.AllocationUID, other.HolderUID = "allocation-2", "allocation-2"
		other.MachineUID = "machine-2"
		other.Project = Project{AuthorityID: "milo-staging", Name: "tenant-b", UID: "project-b"}
		if reverse {
			authority.Bindings = append([]Binding{other}, authority.Bindings...)
		} else {
			authority.Bindings = append(authority.Bindings, other)
		}
		series, err := ProjectReadings(now, policy, authority, []Reading{reading})
		if err != nil || len(series) != 0 {
			t.Fatalf("conflicting device ownership (reverse=%t): %v %v", reverse, series, err)
		}
	}
}

func TestConflictingCapacityBindings(t *testing.T) {
	for _, scope := range []string{"same-project", "cross-project"} {
		t.Run(scope, func(t *testing.T) {
			now, policy, authority, reading := fixture()
			other := authority.Bindings[0]
			other.DeviceUID = "device-2"
			other.AllocationUID, other.HolderUID = "allocation-2", "allocation-2"
			other.MachineUID = "machine-2"
			if scope == "cross-project" {
				other.Project = Project{AuthorityID: "milo-staging", Name: "tenant-b", UID: "project-b"}
			}
			authority.Bindings = append(authority.Bindings, other)
			second := reading
			second.DeviceUID = other.DeviceUID
			series, err := ProjectReadings(now, policy, authority, []Reading{reading, second})
			if err != nil || len(series) != 0 {
				t.Fatalf("conflicting capacity ownership: %v %v", series, err)
			}
		})
	}
}

func TestTwoProjectsRemainIsolated(t *testing.T) {
	now, policy, authority, reading := fixture()
	other := authority.Bindings[0]
	other.DeviceUID, other.CapacityUID = "device-2", "capacity-2"
	other.AllocationUID, other.HolderUID = "allocation-2", "allocation-2"
	other.MachineUID = "machine-2"
	other.Project = Project{AuthorityID: "milo-staging", Name: "tenant-b", UID: "project-b"}
	authority.Bindings = append(authority.Bindings, other)
	second := reading
	second.DeviceUID = other.DeviceUID
	second.Labels = map[string]string{ProjectLabel: "tenant-a"}
	series, err := ProjectReadings(now, policy, authority, []Reading{reading, second})
	if err != nil || len(series) != 2 || series[0].Labels[ProjectLabel] != "tenant-a" || series[1].Labels[ProjectLabel] != "tenant-b" {
		t.Fatalf("cross-project attribution: %v %v", series, err)
	}
}

func TestConcurrentProjection(t *testing.T) {
	now, policy, authority, reading := fixture()
	for range 16 {
		t.Run("parallel", func(t *testing.T) {
			t.Parallel()
			series, err := ProjectReadings(now, policy, authority, []Reading{reading})
			if err != nil || len(series) != 1 {
				t.Fatalf("projection: %v %v", series, err)
			}
		})
	}
}
