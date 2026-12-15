package workflow

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/lewisl/wip-stream-go/internal/git"
)

func TestInitEmptyRemote(t *testing.T) {
	f := newProject(t)
	local := f.first.Root
	original := command(t, local, "rev-parse", "HEAD")
	prompted := false
	result, err := Init(f.first, Options{InitChoice: func(preview InitPreview) (string, error) {
		prompted = true
		if !preview.EmptyRemote || preview.RemoteName != "origin" || preview.Checkout != "main" {
			t.Fatalf("incorrect preview: %+v", preview)
		}
		if command(t, local, "ls-remote", "origin") != "" {
			t.Fatal("inspection published work before approval")
		}
		return "local-work", nil
	}})
	requireOK(t, result, err)
	if !prompted || !result.Published || result.CheckpointCreated || result.Checkout != "main" {
		t.Fatalf("unexpected first publication: %+v", result)
	}
	assertParity(t, f)
	if command(t, f.remote, "rev-parse", "main") != original ||
		command(t, local, "rev-parse", "--abbrev-ref", "@{upstream}") != "origin/main" ||
		command(t, local, "symbolic-ref", "refs/remotes/origin/HEAD") != "refs/remotes/origin/main" ||
		command(t, local, "config", "--get", "wipstream.remote") != "origin" {
		t.Fatal("original commit, upstream, remote HEAD or WipStream selection changed unexpectedly")
	}
	plan := assertReceipt(t, f.first, result.OperationID, "completed").Plan
	updates := plan.RemoteRefUpdates
	if len(updates) != 1 || updates[0].Ref != "refs/heads/main" || updates[0].Expected != nil || git.Value(updates[0].Proposed) != original {
		t.Fatalf("expected an exact creation lease for main: %+v", updates)
	}
	if plan.RemoteHead == nil || plan.RemoteHead.Before != nil || git.Value(plan.RemoteHead.After) != "refs/remotes/origin/main" {
		t.Fatalf("incorrect remote HEAD transition: %+v", plan.RemoteHead)
	}
	get(t, f.first)
	savedWork(t, f.first, "next.txt", "next change\n")
	assertParity(t, f)
	assertNoIncomplete(t, f.first)
}

func TestInitEmptyRemoteRequiresLocalAuthority(t *testing.T) {
	f := newProject(t)
	write(t, f.first.Root, "draft.txt", "keep me\n")
	for _, tc := range []struct{ choice, code string }{
		{"", "AUTHORITY_CHOICE_REQUIRED"},
		{"cancel", "CANCELLED"},
		{"remote", "INVALID_AUTHORITY"},
		{"reconcile", "INVALID_AUTHORITY"},
	} {
		unchangedRefusal(t, f, tc.code, func() (Result, error) {
			return Init(f.first, Options{Authority: tc.choice, Discard: true})
		})
	}
	command(t, f.first.Root, "branch", "topic")
	result, err := Init(f.first, Options{Authority: "local-work"})
	requireOK(t, result, err)
	if !result.CheckpointCreated || command(t, f.remote, "show", "main:draft.txt") != "keep me" ||
		command(t, f.first.Root, "config", "--get", "branch.topic.merge") != "refs/heads/topic" {
		t.Fatal("expected a checkpoint and tracking for all local branches")
	}
	assertParity(t, f)
}

func TestInitMissingHeadIsNotProofOfEmptyRemote(t *testing.T) {
	for _, scenario := range []string{"broken-default", "tag-only", "already-initialized", "previously-tracked"} {
		t.Run(scenario, func(t *testing.T) {
			f := newProject(t)
			local := f.first.Root
			switch scenario {
			case "broken-default":
				command(t, local, "push", "origin", "main:other")
			case "tag-only":
				command(t, local, "push", "origin", "HEAD:refs/tags/present")
			case "already-initialized":
				command(t, local, "config", "wipstream.remote", "origin")
			case "previously-tracked":
				command(t, local, "push", "origin", "main:other")
				command(t, local, "push", f.remote, ":other")
				command(t, local, "rev-parse", "--verify", "refs/remotes/origin/other")
			}
			unchangedRefusal(t, f, "REMOTE_HEAD_MISSING", func() (Result, error) {
				return Init(f.first, Options{Authority: "local-work"})
			})
		})
	}
}

func TestInitEmptyRemoteChangedDuringApprovalOrCheckpoint(t *testing.T) {
	for _, stage := range []string{"approval", "checkpoint"} {
		t.Run(stage, func(t *testing.T) {
			f := newProject(t)
			write(t, f.first.Root, "draft.txt", "local\n")
			publish := func() {
				command(t, f.first.Root, "push", f.remote, "HEAD:refs/heads/other")
			}
			opts := Options{InitChoice: func(InitPreview) (string, error) {
				if stage == "approval" {
					publish()
				}
				return "local-work", nil
			}, Message: func(string) (string, error) {
				if stage != "checkpoint" {
					t.Fatal("stale approval reached the checkpoint")
				}
				publish()
				return "local checkpoint", nil
			}}
			result, err := Init(f.first, opts)
			requireError(t, err, "SETUP_STATE_CHANGED")
			if result.CheckpointCreated != (stage == "checkpoint") || result.Published || result.OperationID != "" {
				t.Fatalf("unexpected result: %+v", result)
			}
			if command(t, f.remote, "for-each-ref", "--format=%(refname)") != "refs/heads/other" {
				t.Fatal("stale approval published a local branch")
			}
			assertNoIncomplete(t, f.first)
		})
	}
}

func TestInitEmptyRemoteCompetingFirstPush(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX pre-push hook")
	}
	f := newProject(t)
	local := f.first.Root
	otherTip := command(t, local, "rev-parse", "HEAD")
	commitFile(t, f.first, "mine.txt", "local\n")
	command(t, local, "branch", "topic")
	// A competing publisher creates main during the dry run. The real push
	// must refuse even a fast-forward and leave topic unpublished.
	hook := filepath.Join(local, ".git", "hooks", "pre-push")
	script := "#!/bin/sh\ngit push --no-verify \"$2\" HEAD^:refs/heads/main\n"
	if err := os.WriteFile(hook, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	result, err := Init(f.first, Options{Authority: "local-work"})
	if err == nil || result.Published {
		t.Fatalf("competing push was not refused: %+v", result)
	}
	if command(t, f.remote, "for-each-ref", "--format=%(refname) %(objectname)") != "refs/heads/main "+otherTip {
		t.Fatal("first push overwrote competing work or published topic")
	}
	receipt := assertReceipt(t, f.first, result.OperationID, "in-progress")
	if receipt.Phase != "before-remote-push" {
		t.Fatalf("unexpected interruption phase: %s", receipt.Phase)
	}
}
