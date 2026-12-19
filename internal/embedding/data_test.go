//go:build multiplexer

package embedding

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCelestiaAppV7(t *testing.T) {
	realData := v7binaryCompressed
	defer func() {
		v7binaryCompressed = realData
	}()

	testCases := []struct {
		name            string
		modifyFn        func()
		expectedVersion string
		expectedError   error
	}{
		{
			name: "valid binary data",
			modifyFn: func() {
				v7binaryCompressed = realData
			},
			expectedVersion: v7Version,
		},
		{
			name: "nil binaryCompressed",
			modifyFn: func() {
				v7binaryCompressed = nil
			},
			expectedError: fmt.Errorf("no binary data available for platform %s", platform()),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.modifyFn()
			version, binary, err := CelestiaAppV7()

			if tc.expectedError != nil {
				assert.Error(t, err)
				assert.Equal(t, tc.expectedError, err)
				assert.Empty(t, version)
				assert.Nil(t, binary)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedVersion, version)
				assert.NotEmpty(t, binary)
			}
		})
	}
}

func TestCelestiaAppV8(t *testing.T) {
	realData := v8binaryCompressed
	defer func() {
		v8binaryCompressed = realData
	}()

	testCases := []struct {
		name            string
		modifyFn        func()
		expectedVersion string
		expectedError   error
	}{
		{
			name: "valid binary data",
			modifyFn: func() {
				v8binaryCompressed = realData
			},
			expectedVersion: v8Version,
		},
		{
			name: "nil binaryCompressed",
			modifyFn: func() {
				v8binaryCompressed = nil
			},
			expectedError: fmt.Errorf("no binary data available for platform %s", platform()),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.modifyFn()
			version, binary, err := CelestiaAppV8()

			if tc.expectedError != nil {
				assert.Error(t, err)
				assert.Equal(t, tc.expectedError, err)
				assert.Empty(t, version)
				assert.Nil(t, binary)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedVersion, version)
				assert.NotEmpty(t, binary)
			}
		})
	}
}

func TestCelestiaAppV9(t *testing.T) {
	realData := v9binaryCompressed
	defer func() {
		v9binaryCompressed = realData
	}()

	testCases := []struct {
		name            string
		modifyFn        func()
		expectedVersion string
		expectedError   error
	}{
		{
			name: "valid binary data",
			modifyFn: func() {
				v9binaryCompressed = realData
			},
			expectedVersion: v9Version,
		},
		{
			name: "nil binaryCompressed",
			modifyFn: func() {
				v9binaryCompressed = nil
			},
			expectedError: fmt.Errorf("no binary data available for platform %s", platform()),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.modifyFn()
			version, binary, err := CelestiaAppV9()

			if tc.expectedError != nil {
				assert.Error(t, err)
				assert.Equal(t, tc.expectedError, err)
				assert.Empty(t, version)
				assert.Nil(t, binary)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedVersion, version)
				assert.NotEmpty(t, binary)
			}
		})
	}
}

func TestCelestiaAppV3(t *testing.T) {
	// prevent messing with other tests by modifying this.
	realData := v3binaryCompressed
	defer func() {
		v3binaryCompressed = realData
	}()

	testCases := []struct {
		name            string
		modifyFn        func()
		expectedVersion string
		expectedError   error
	}{
		{
			name: "valid binary data",
			modifyFn: func() {
				v3binaryCompressed = realData
			},
			expectedVersion: v3Version,
		},
		{
			name: "nil binaryCompressed",
			modifyFn: func() {
				v3binaryCompressed = nil
			},
			expectedError: fmt.Errorf("no binary data available for platform %s", platform()),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.modifyFn()
			version, binary, err := CelestiaAppV3()

			if tc.expectedError != nil {
				assert.Error(t, err)
				assert.Equal(t, tc.expectedError, err)
				assert.Empty(t, version)
				assert.Nil(t, binary)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedVersion, version)
				assert.NotEmpty(t, binary)
			}
		})
	}
}

func TestCelestiaAppV10(t *testing.T) {
	realData := v10binaryCompressed
	defer func() {
		v10binaryCompressed = realData
	}()

	testCases := []struct {
		name            string
		modifyFn        func()
		expectedVersion string
		expectedError   error
	}{
		{
			name: "valid binary data",
			modifyFn: func() {
				v10binaryCompressed = realData
			},
			expectedVersion: v10Version,
		},
		{
			name: "nil binaryCompressed",
			modifyFn: func() {
				v10binaryCompressed = nil
			},
			expectedError: fmt.Errorf("no binary data available for platform %s", platform()),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.modifyFn()
			version, binary, err := CelestiaAppV10()

			if tc.expectedError != nil {
				assert.Error(t, err)
				assert.Equal(t, tc.expectedError, err)
				assert.Empty(t, version)
				assert.Nil(t, binary)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedVersion, version)
				assert.NotEmpty(t, binary)
			}
		})
	}
}

func TestCelestiaAppV11(t *testing.T) {
	realData := v11binaryCompressed
	defer func() {
		v11binaryCompressed = realData
	}()

	testCases := []struct {
		name            string
		modifyFn        func()
		expectedVersion string
		expectedError   error
	}{
		{
			name: "valid binary data",
			modifyFn: func() {
				v11binaryCompressed = realData
			},
			expectedVersion: v11Version,
		},
		{
			name: "nil binaryCompressed",
			modifyFn: func() {
				v11binaryCompressed = nil
			},
			expectedError: fmt.Errorf("no binary data available for platform %s", platform()),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.modifyFn()
			version, binary, err := CelestiaAppV11()

			if tc.expectedError != nil {
				assert.Error(t, err)
				assert.Equal(t, tc.expectedError, err)
				assert.Empty(t, version)
				assert.Nil(t, binary)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedVersion, version)
				assert.NotEmpty(t, binary)
			}
		})
	}
}

func TestCelestiaAppV12(t *testing.T) {
	realData := v12binaryCompressed
	defer func() {
		v12binaryCompressed = realData
	}()

	testCases := []struct {
		name            string
		modifyFn        func()
		expectedVersion string
		expectedError   error
	}{
		{
			name: "valid binary data",
			modifyFn: func() {
				v12binaryCompressed = realData
			},
			expectedVersion: v12Version,
		},
		{
			name: "nil binaryCompressed",
			modifyFn: func() {
				v12binaryCompressed = nil
			},
			expectedError: fmt.Errorf("no binary data available for platform %s", platform()),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.modifyFn()
			version, binary, err := CelestiaAppV12()

			if tc.expectedError != nil {
				assert.Error(t, err)
				assert.Equal(t, tc.expectedError, err)
				assert.Empty(t, version)
				assert.Nil(t, binary)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedVersion, version)
				assert.NotEmpty(t, binary)
			}
		})
	}
}
