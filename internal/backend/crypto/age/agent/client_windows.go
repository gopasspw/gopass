//go:build windows

package agent

import "path/filepath"

func (c *Client) checkSocketSecurity() error {
	if err := verifyOwnerOnlyACL(filepath.Dir(c.socketPath), true); err != nil {
		return err
	}

	return verifyOwnerOnlyACL(c.socketPath, false)
}
