package chserver

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/proximile/proxiport/server/api/users"
	"github.com/proximile/proxiport/server/clients/clienttunnel"
)

func TestSSHCredentialRef(t *testing.T) {
	ref, ok := sshCredentialRef(1, "", "ssh:root", "c1")
	assert.True(t, ok)
	assert.Equal(t, clienttunnel.SSHCredentialRef{ID: 1, Username: "root", Global: true}, ref)

	ref, ok = sshCredentialRef(2, "c1", "ssh:admin", "c1")
	assert.True(t, ok)
	assert.Equal(t, clienttunnel.SSHCredentialRef{ID: 2, Username: "admin"}, ref)

	_, ok = sshCredentialRef(3, "c2", "ssh:admin", "c1")
	assert.False(t, ok, "a credential of another client")
	_, ok = sshCredentialRef(4, "", "password", "c1")
	assert.False(t, ok, "not a ssh credential")
	_, ok = sshCredentialRef(5, "", "ssh:root", "")
	assert.False(t, ok, "no client")
}

func TestIsMemberOf(t *testing.T) {
	u := &users.User{Username: "a", Groups: []string{"ops"}}
	assert.True(t, isMemberOf(u, ""))
	assert.True(t, isMemberOf(u, "ops"))
	assert.False(t, isMemberOf(u, "admins"))
}
