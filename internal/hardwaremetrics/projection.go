package hardwaremetrics

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

const ProjectLabel = "resourcemanager_datumapis_com_project_name"

var ErrAuthorityUnavailable = errors.New("hardware metric authority unavailable")

type Project struct {
	AuthorityID string
	Name        string
	UID         string
}

type Binding struct {
	DeviceUID     string
	CapacityUID   string
	AllocationUID string
	MachineUID    string
	Namespace     string
	MachineName   string
	Project       Project
	HolderUID     string
	ActivatedAt   time.Time
	Active        bool
	Releasing     bool
}

type AuthoritySnapshot struct {
	ObservedAt time.Time
	Revision   string
	Complete   bool
	Bindings   []Binding
}

type Policy struct {
	ScrapeInterval  time.Duration
	MaxSampleAge    time.Duration
	MaxAuthorityAge time.Duration
}

type Reading struct {
	DeviceUID  string
	Name       string
	Component  uint32
	Value      *float64
	ObservedAt time.Time
	Labels     map[string]string
}

type Series struct {
	Name      string
	Labels    map[string]string
	Value     float64
	Timestamp time.Time
}

func ProjectReadings(now time.Time, policy Policy, authority AuthoritySnapshot, readings []Reading) ([]Series, error) {
	if now.IsZero() || policy.ScrapeInterval <= 0 || policy.MaxSampleAge <= 0 || policy.MaxAuthorityAge <= 0 ||
		!authority.Complete || strings.TrimSpace(authority.Revision) == "" || !fresh(now, authority.ObservedAt, policy.MaxAuthorityAge) {
		return nil, ErrAuthorityUnavailable
	}
	bindings := make(map[string]Binding)
	counts := make(map[string]int)
	capacityCounts := make(map[string]int)
	allocationCounts := make(map[string]int)
	machineCounts := make(map[string]int)
	for _, binding := range authority.Bindings {
		counts[binding.DeviceUID]++
		capacityCounts[binding.CapacityUID]++
		allocationCounts[binding.AllocationUID]++
		machineCounts[binding.machineKey()]++
		bindings[binding.DeviceUID] = binding
	}
	var projected []Series
	keys := make(map[string]bool)
	for _, reading := range readings {
		binding, found := bindings[reading.DeviceUID]
		if !found || counts[reading.DeviceUID] != 1 || capacityCounts[binding.CapacityUID] != 1 || allocationCounts[binding.AllocationUID] != 1 ||
			machineCounts[binding.machineKey()] != 1 || !binding.valid() ||
			!fresh(now, reading.ObservedAt, policy.MaxSampleAge) || reading.ObservedAt.After(authority.ObservedAt) ||
			reading.ObservedAt.Before(binding.ActivatedAt.Add(policy.ScrapeInterval)) ||
			reading.Value == nil || math.IsNaN(*reading.Value) || math.IsInf(*reading.Value, 0) {
			continue
		}
		var name string
		switch reading.Name {
		case "idrac_sensors_temperature":
			name = "datum_metal_hardware_temperature_celsius"
		case "idrac_sensors_fan_speed":
			if *reading.Value < 0 {
				continue
			}
			name = "datum_metal_hardware_fan_speed_rpm"
		default:
			continue
		}
		component := strconv.FormatUint(uint64(reading.Component), 10)
		key := reading.DeviceUID + "\x00" + name + "\x00" + component
		if keys[key] {
			return nil, errors.New("duplicate hardware reading identity")
		}
		keys[key] = true
		projected = append(projected, Series{
			Name: name,
			Labels: map[string]string{
				ProjectLabel:        binding.Project.Name,
				"project_uid":       binding.Project.UID,
				"project_authority": binding.Project.AuthorityID,
				"allocation_uid":    binding.AllocationUID,
				"machine_uid":       binding.MachineUID,
				"namespace":         binding.Namespace,
				"machine":           binding.MachineName,
				"component":         component,
			},
			Value: *reading.Value, Timestamp: reading.ObservedAt,
		})
	}
	return projected, nil
}

func fresh(now, observed time.Time, maximum time.Duration) bool {
	return !observed.IsZero() && !observed.After(now) && now.Sub(observed) < maximum
}

func (binding Binding) valid() bool {
	for _, value := range []string{binding.DeviceUID, binding.CapacityUID, binding.AllocationUID, binding.MachineUID,
		binding.Namespace, binding.MachineName, binding.Project.AuthorityID, binding.Project.Name, binding.Project.UID} {
		if strings.TrimSpace(value) == "" || strings.ContainsRune(value, '\x00') {
			return false
		}
	}
	return binding.Active && !binding.Releasing && binding.HolderUID == binding.AllocationUID && !binding.ActivatedAt.IsZero()
}

func (binding Binding) machineKey() string {
	return binding.Project.AuthorityID + "\x00" + binding.Project.UID + "\x00" + binding.MachineUID
}
