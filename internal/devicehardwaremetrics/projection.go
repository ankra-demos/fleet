// Package devicehardwaremetrics projects current samples for inventory-owning
// projects. It provides no authority reader, production proof, or publisher.
package devicehardwaremetrics

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"time"
)

const (
	ProjectLabel      = "resourcemanager_datumapis_com_project_name"
	FanFamily         = "idrac_sensors_fan_speed"
	TemperatureFamily = "idrac_sensors_temperature"
	MaxComponent      = 4095
	Visibility        = "inventory_owner"
)

var (
	ErrAuthorityUnavailable = errors.New("device hardware metric authority unavailable")
	ErrDuplicateReading     = errors.New("duplicate device hardware reading identity")
	identifier              = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,252}$`)
	deviceName              = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
)

// Evidence identifies a trusted adapter's authoritative read. A string revision
// or a recent timestamp supplied by an untrusted caller is not proof.
type Evidence struct {
	Revision   string
	ObservedAt time.Time
}

type Project struct {
	AuthorityID, Name, UID string
	Evidence               Evidence
	Deleting               bool
}

type Device struct {
	Name, UID string
	Evidence  Evidence
	Deleting  bool
	// OwnershipID changes on every ownership transition, including A -> B -> A.
	OwnershipID string
	OwnedSince  time.Time
}

// Sensor is a stable, qualified adapter-assigned identity, not a scrape index
// or a truncated/hash-derived arbitrary BMC label. Each family needs unit and
// missingness qualification for the physical target's hardware/firmware.
type Sensor struct {
	Family    string
	Component uint32
}

type Mapping struct {
	Evidence                        Evidence
	DeviceUID, PhysicalID, TargetID string
	ValidSince                      time.Time
	Sensors                         []Sensor
}

type Binding struct {
	Device  Device
	Project Project
	Mapping Mapping
}

// Snapshot is an immutable adapter result, not an API or an authentication
// mechanism. Complete requires coherent coverage of all relevant authorities;
// see the component contract before implementing an adapter.
type Snapshot struct {
	Evidence Evidence
	Complete bool
	Bindings []Binding
}

type Policy struct {
	MaxAuthorityAge, MaxSampleAge time.Duration
}

// Reading's identity is attached by the trusted collector before collection,
// never reconstructed from incoming metric labels after ownership changes.
type Reading struct {
	DeviceUID, OwnershipID, MappingRevision string
	ProjectUID, ProjectAuthority            string
	Sensor                                  Sensor
	Value                                   *float64
	ObservedAt                              time.Time
	Labels                                  map[string]string
}

type Series struct {
	Name      string
	Labels    map[string]string
	Value     float64
	Timestamp time.Time
}

// ProjectReadings fails the entire batch closed on invalid or ambiguous
// authority. Invalid values/families are omitted; duplicate sensor identities
// reject the batch even if one duplicate has an invalid value.
// Inputs must remain immutable for the duration of the call.
func ProjectReadings(now time.Time, policy Policy, snapshot Snapshot, readings []Reading) ([]Series, error) {
	if now.IsZero() || policy.MaxAuthorityAge <= 0 || policy.MaxSampleAge <= 0 || !snapshot.Complete ||
		!validEvidence(now, snapshot.Evidence, policy.MaxAuthorityAge) {
		return nil, ErrAuthorityUnavailable
	}
	bindings := make(map[string]Binding)
	physical, targets, names := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	projectsByRoute, projectsByUID := make(map[string]Project), make(map[string]Project)
	for _, b := range snapshot.Bindings {
		if !b.valid(now, policy, snapshot.Evidence.ObservedAt) {
			return nil, ErrAuthorityUnavailable
		}
		nameKey := b.Project.AuthorityID + "\x00" + b.Project.UID + "\x00" + b.Device.Name
		if _, exists := bindings[b.Device.UID]; exists || physical[b.Mapping.PhysicalID] || targets[b.Mapping.TargetID] || names[nameKey] {
			return nil, ErrAuthorityUnavailable
		}
		// The existing transport routes by project name alone. Reject even
		// cross-authority route collisions rather than relying on extra labels.
		uidKey := b.Project.AuthorityID + "\x00" + b.Project.UID
		if previous, ok := projectsByRoute[b.Project.Name]; ok && previous != b.Project {
			return nil, ErrAuthorityUnavailable
		}
		if previous, ok := projectsByUID[uidKey]; ok && previous != b.Project {
			return nil, ErrAuthorityUnavailable
		}
		bindings[b.Device.UID] = b
		physical[b.Mapping.PhysicalID], targets[b.Mapping.TargetID], names[nameKey] = true, true, true
		projectsByRoute[b.Project.Name], projectsByUID[uidKey] = b.Project, b.Project
	}
	seen := make(map[string]bool)
	var result []Series
	for _, r := range readings {
		key := r.DeviceUID + "\x00" + r.Sensor.Family + "\x00" + strconv.FormatUint(uint64(r.Sensor.Component), 10)
		if seen[key] {
			return nil, ErrDuplicateReading
		}
		seen[key] = true
		b, found := bindings[r.DeviceUID]
		if !found || r.OwnershipID != b.Device.OwnershipID || r.MappingRevision != b.Mapping.Evidence.Revision ||
			r.ProjectUID != b.Project.UID || r.ProjectAuthority != b.Project.AuthorityID ||
			!fresh(now, r.ObservedAt, policy.MaxSampleAge) || !r.ObservedAt.After(b.Device.OwnedSince) ||
			!r.ObservedAt.After(b.Mapping.ValidSince) ||
			r.Value == nil || math.IsNaN(*r.Value) || math.IsInf(*r.Value, 0) {
			continue
		}
		// All final authority reads must follow collection, not just snapshot assembly.
		if r.ObservedAt.After(b.Device.Evidence.ObservedAt) || r.ObservedAt.After(b.Project.Evidence.ObservedAt) ||
			r.ObservedAt.After(b.Mapping.Evidence.ObservedAt) {
			continue
		}
		qualified := false
		for _, sensor := range b.Mapping.Sensors {
			if sensor == r.Sensor {
				qualified = true
				break
			}
		}
		if !qualified {
			continue
		}
		name := outputFamily(r.Sensor.Family)
		if name == "" || (r.Sensor.Family == FanFamily && *r.Value < 0) {
			continue
		}
		result = append(result, Series{
			Name: name, Value: *r.Value, Timestamp: r.ObservedAt,
			Labels: map[string]string{
				ProjectLabel: b.Project.Name, "project_uid": b.Project.UID, "project_authority": b.Project.AuthorityID,
				"device": b.Device.Name, "device_uid": b.Device.UID,
				"visibility": Visibility,
				"component":  strconv.FormatUint(uint64(r.Sensor.Component), 10),
			},
		})
	}
	return result, nil
}

func (b Binding) valid(now time.Time, policy Policy, snapshotTime time.Time) bool {
	for _, value := range []string{b.Device.UID, b.Device.OwnershipID, b.Project.AuthorityID, b.Project.Name, b.Project.UID,
		b.Mapping.DeviceUID, b.Mapping.PhysicalID, b.Mapping.TargetID} {
		if !identifier.MatchString(value) {
			return false
		}
	}
	if !deviceName.MatchString(b.Device.Name) || b.Device.Deleting || b.Project.Deleting ||
		b.Mapping.DeviceUID != b.Device.UID {
		return false
	}
	for _, e := range []Evidence{b.Device.Evidence, b.Project.Evidence, b.Mapping.Evidence} {
		if !validEvidence(now, e, policy.MaxAuthorityAge) || e.ObservedAt.After(snapshotTime) {
			return false
		}
	}
	if !started(b.Device.OwnedSince, b.Device.Evidence.ObservedAt) || !started(b.Mapping.ValidSince, b.Mapping.Evidence.ObservedAt) {
		return false
	}
	if len(b.Mapping.Sensors) == 0 || len(b.Mapping.Sensors) > 2*(MaxComponent+1) {
		return false
	}
	seen := make(map[Sensor]bool)
	for _, sensor := range b.Mapping.Sensors {
		if outputFamily(sensor.Family) == "" || sensor.Component > MaxComponent || seen[sensor] {
			return false
		}
		seen[sensor] = true
	}
	return true
}

func outputFamily(family string) string {
	switch family {
	case FanFamily:
		return "datum_fleet_device_hardware_fan_speed_rpm"
	case TemperatureFamily:
		return "datum_fleet_device_hardware_temperature_celsius"
	default:
		return ""
	}
}

func validEvidence(now time.Time, evidence Evidence, maximum time.Duration) bool {
	return identifier.MatchString(evidence.Revision) && fresh(now, evidence.ObservedAt, maximum)
}

func started(start, observed time.Time) bool { return !start.IsZero() && !start.After(observed) }

func fresh(now, observed time.Time, maximum time.Duration) bool {
	return !observed.IsZero() && !observed.After(now) && now.Sub(observed) < maximum
}
