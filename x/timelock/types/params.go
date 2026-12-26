package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	// TimelockParamsSchemaVersionV1 is the only parameter body version.
	TimelockParamsSchemaVersionV1 = uint32(1)

	maxDelaySeconds       = uint64(30 * 24 * 60 * 60)
	maxMessagesLimit      = uint32(100)
	maxExecutionsLimit    = uint32(100)
	maxOperationGasLimit  = uint64(100_000_000)
	defaultDelaySeconds   = uint64(48 * 60 * 60)
	defaultOperationGas   = uint64(20_000_000)
	defaultMessagesLimit  = uint32(16)
	defaultExecutionLimit = uint32(8)
)

// DefaultParams is the preset 48 hour delay.
func DefaultParams() TimelockParamsV1 {
	return TimelockParamsV1{
		SchemaVersion:           TimelockParamsSchemaVersionV1,
		DelaySeconds:            defaultDelaySeconds,
		MaxMessagesPerOperation: defaultMessagesLimit,
		MaxExecutionsPerBlock:   defaultExecutionLimit,
		MaxOperationGas:         defaultOperationGas,
	}
}

// Validate refuses a zero delay or an unbounded amount of block work.
func (p TimelockParamsV1) Validate() error {
	if p.SchemaVersion != TimelockParamsSchemaVersionV1 {
		return fmt.Errorf("schema_version must be %d", TimelockParamsSchemaVersionV1)
	}
	if p.DelaySeconds == 0 || p.DelaySeconds > maxDelaySeconds {
		return fmt.Errorf("delay_seconds must be in [1, %d]", maxDelaySeconds)
	}
	if p.MaxMessagesPerOperation == 0 || p.MaxMessagesPerOperation > maxMessagesLimit ||
		p.MaxExecutionsPerBlock == 0 || p.MaxExecutionsPerBlock > maxExecutionsLimit ||
		p.MaxOperationGas == 0 || p.MaxOperationGas > maxOperationGasLimit {
		return fmt.Errorf("an operation limit is out of range")
	}
	// An empty canceller turns cancelling off.
	if p.CancellerAddress != "" {
		if _, err := shared.CanonicalBech32Address("canceller_address", p.CancellerAddress); err != nil {
			return err
		}
	}
	return nil
}
