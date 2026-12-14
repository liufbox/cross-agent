package main

import (
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestAGYWindowsStatusInheritsPrivateACL(t *testing.T) {
	home := t.TempDir()
	project := createAGYProjects(t, home, 1)[0]
	const session = "f3e4567b-e89b-42d3-a456-426614174031"
	if err := runAGYHook(t, home, project, agyHookEvent{HookEventName: "PreInvocation", ConversationID: session, LastUserInput: "AgentLink 看板登记 qa"}, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	path, err := agyStatusPath(home, project, session)
	if err != nil {
		t.Fatal(err)
	}
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{filepath.Dir(path), path} {
		sd, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		acl, _, err := sd.DACL()
		if err != nil || acl == nil || acl.AceCount != 3 {
			t.Fatalf("unexpected ACL: %v / %v", acl, err)
		}
		foundUser := false
		for i := uint32(0); i < uint32(acl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(acl, i, &ace); err != nil {
				t.Fatal(err)
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if sid.Equals(token.User.Sid) {
				foundUser = true
			} else if !sid.IsWellKnown(windows.WinLocalSystemSid) && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
				t.Fatal("status shared with a different principal")
			}
		}
		if !foundUser {
			t.Fatal("missing current user")
		}
	}
}
