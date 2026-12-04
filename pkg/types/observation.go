// SPDX-FileCopyrightText: 2026 cobaltcore-dev contributors
// SPDX-License-Identifier: Apache-2.0

// Package types defines core domain types for the libvirt-kubernetes operator.
package types

import (
	"time"

	"github.com/digitalocean/go-libvirt"
)

// ObservationSource indicates why an observation was made.
type ObservationSource string

const (
	SourcePoll    ObservationSource = "poll"
	SourceEvent   ObservationSource = "event"
	SourceStartup ObservationSource = "startup"
	SourceUnknown ObservationSource = "unknown"
)

// ObservationStep describes which value owns the exported time window.
type ObservationStep string

const (
	// StepPre means value is valid from prevObserved to observed.
	StepPre ObservationStep = "pre"
	// StepPost means prevValue is valid from prevObserved to queried, while value
	// is the current value established at observed.
	StepPost ObservationStep = "post"
)

// ObservedValue tracks a single observed value with timestamp-window metadata.
//
// Step determines how to interpret the window bounded by prev* and the current
// timestamps. With StepPre, value owns the window from prevObserved to observed.
// With StepPost, prevValue owns the closed window from prevObserved to queried,
// while value is the current value established at observed. Repeated
// observations of the same value extend or convert to the current-value window
// without rotating prevValue.
type ObservedValue[T comparable] struct {
	Value          T                 `json:"value"`
	Queried        time.Time         `json:"queried"`
	Observed       time.Time         `json:"observed"`
	Src            ObservationSource `json:"src"`
	Step           ObservationStep   `json:"step"`
	PrevValue      T                 `json:"prevValue,omitempty"`
	PrevValueKnown bool              `json:"-"`
	PrevSrc        ObservationSource `json:"prevSrc,omitempty"`
	PrevQueried    time.Time         `json:"prevQueried,omitzero"`
	PrevObserved   time.Time         `json:"prevObserved,omitzero"`
}

// Update records an observation. The first observation starts a StepPre
// current-value window with an unknown prevValue. A value change emits StepPost:
// the closed window belongs to the value transitioned out of, and the new value
// is current at observed. The next same-value observation converts the record to
// StepPre for the current value's own window.
func (o *ObservedValue[T]) Update(value T, queried, observed time.Time, src ObservationSource) {
	if !o.IsSet() {
		o.Step = StepPre
		o.PrevValueKnown = false
		o.PrevSrc = src
		o.PrevQueried = queried
		o.PrevObserved = observed
	} else if o.Value != value {
		if o.Step == StepPost {
			// The current value only existed as the right-edge point of a previous
			// StepPost record, so its slot starts at the previous current sample.
			o.PrevSrc = o.Src
			o.PrevQueried = o.Queried
			o.PrevObserved = o.Observed
		}
		o.PrevValue = o.Value
		o.PrevValueKnown = true
		o.Step = StepPost
	} else if o.Step == StepPost {
		// The previous record closed the old value's window and established the
		// current value at o.Observed. This same-value observation turns that point
		// into the start of the current value's StepPre window.
		o.PrevSrc = o.Src
		o.PrevQueried = o.Queried
		o.PrevObserved = o.Observed
		o.Step = StepPre
	} else if o.Step == "" {
		o.Step = StepPre
	}
	o.Value = value
	o.Queried = queried
	o.Observed = observed
	o.Src = src
}

// IsSet returns true if this observation has been set at least once.
func (o *ObservedValue[T]) IsSet() bool {
	return !o.Queried.IsZero()
}

// MigrationObservation holds raw job stats from DomainGetJobStats.
// Only set when jobType != DomainJobNone.
type MigrationObservation struct {
	JobType   libvirt.DomainJobType
	Operation libvirt.DomainJobOperation
}

// Observation is the raw input from libvirt to the state tracker.
type Observation struct {
	// Identity
	UUID          string
	Name          string
	LibvirtDriver string

	// State from DomainGetInfo
	State     LibvirtState
	MaxMem    uint64
	Memory    uint64
	NrVirtCPU uint16
	CPUTime   uint64

	// StateReasonCode from DomainGetState (reason code for the current state)
	StateReasonCode int32

	// Optional: hash of domain XML for change detection
	XMLHash string
	// Optional: raw XML from DomainGetXMLDesc; only set when XMLHash is set
	XML string

	// Timestamps
	Queried  time.Time
	Observed time.Time
	Source   ObservationSource

	// Deletion flag
	IsDeleted bool

	// Migration job stats from DomainGetJobStats; nil when jobType=none
	MigrationInfo *MigrationObservation
}
