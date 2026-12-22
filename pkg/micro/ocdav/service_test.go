// Copyright 2018-2021 CERN
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// In applying this license, CERN does not waive the privileges and immunities
// granted to it by virtue of its status as an Intergovernmental Organization
// or submit itself to any jurisdiction.

package ocdav

import (
	"testing"

	"github.com/owncloud/reva/v2/internal/http/services/owncloud/ocdav"
)

func TestSetDefaultsPassesPropfindOptions(t *testing.T) {
	for _, val := range []bool{true, false} {
		sopts := newOptions(
			AllowDepthInfinity(val),
			DisablePropfindPublicLinkResolution(val),
			ResolveLegacyRootProperties(val),
		)
		// avoid building a gateway selector for the default lock system
		sopts.lockSystem = ocdav.NewCS3LS(nil)

		if err := setDefaults(&sopts); err != nil {
			t.Fatalf("setDefaults: %v", err)
		}
		if sopts.config.AllowPropfindDepthInfinitiy != val {
			t.Errorf("AllowPropfindDepthInfinitiy = %v, want %v", sopts.config.AllowPropfindDepthInfinitiy, val)
		}
		if sopts.config.DisablePropfindPublicLinkResolution != val {
			t.Errorf("DisablePropfindPublicLinkResolution = %v, want %v", sopts.config.DisablePropfindPublicLinkResolution, val)
		}
		if sopts.config.ResolveLegacyRootProperties != val {
			t.Errorf("ResolveLegacyRootProperties = %v, want %v", sopts.config.ResolveLegacyRootProperties, val)
		}
	}
}
