/*
   Copyright The containerd Authors.

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
*/

package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Policy is deliberately outside both provider-writable socket directories.
func (r *providerRegistry) primary(ctx context.Context, handler string) (string, error) {
	if r == nil {
		return "", nil
	}
	if !filepath.IsLocal(handler) || filepath.Base(handler) != handler || handler == "." {
		return "", fmt.Errorf("invalid sandbox handler %q", handler)
	}
	path := filepath.Join(r.policyDir, handler)
	for _, p := range []string{r.policyDir, path} {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 || (p == path && (!info.Mode().IsRegular() || info.Size() > 64)) || (p != path && !info.IsDir()) {
			return "", fmt.Errorf("unsafe sandbox policy %q", p)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(data))
	if !providerID.MatchString(name) {
		return "", fmt.Errorf("invalid primary provider in %q", path)
	}
	return r.lookup(ctx, name, true)
}
