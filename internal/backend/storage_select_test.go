package backend

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelectStorage(t *testing.T) {
	var (
		git       = StorageFiles{Git: true}
		jj        = StorageFiles{JJ: true}
		gitJJ     = StorageFiles{Git: true, JJ: true}
		fossil    = StorageFiles{Fossil: true}
		crypt     = StorageFiles{Git: true, CryptFS: true}
		fossilGit = StorageFiles{Fossil: true, Git: true}
		fossilJJ  = StorageFiles{Fossil: true, JJ: true}
	)

	for _, tc := range []struct {
		name string
		in   StorageInputs
		want StorageChoice
		// wantErr is the backend the files select when the store is refused
		wantErr string
	}{
		// 1. requested
		{name: "requested", in: StorageInputs{Requested: "jjfs", Recorded: "fs", User: "fossilfs", Store: "cryptfs", Files: git}, want: StorageChoice{Backend: "jjfs"}},
		{name: "requested fs over git", in: StorageInputs{Requested: "fs", Files: git}, want: StorageChoice{Backend: "fs"}},

		// 2. recorded jjfs, fossilfs, cryptfs or fs
		{name: "recorded jjfs", in: StorageInputs{Recorded: "jjfs", Files: gitJJ}, want: StorageChoice{Backend: "jjfs", Record: "jjfs"}},
		{name: "recorded jjfs without .jj", in: StorageInputs{Recorded: "jjfs", Files: git}, wantErr: "gitfs"},
		{name: "recorded jjfs without .jj, user jjfs", in: StorageInputs{Recorded: "jjfs", User: "jjfs", Store: "jjfs"}, wantErr: "fs"},
		{name: "recorded cryptfs", in: StorageInputs{Recorded: "cryptfs", Files: crypt}, want: StorageChoice{Backend: "cryptfs", Record: "cryptfs"}},
		{name: "recorded cryptfs without mapping", in: StorageInputs{Recorded: "cryptfs", Files: git}, wantErr: "gitfs"},
		{name: "recorded fossilfs in a mixed checkout", in: StorageInputs{Recorded: "fossilfs", Files: fossilGit}, want: StorageChoice{Backend: "fossilfs", Record: "fossilfs"}},
		{name: "recorded fossilfs without marker", in: StorageInputs{Recorded: "fossilfs", Files: jj}, wantErr: "jjfs"},
		{name: "recorded fs over git", in: StorageInputs{Recorded: "fs", Files: git}, want: StorageChoice{Backend: "fs", Record: "fs"}},
		{name: "recorded fs wins over every config", in: StorageInputs{Recorded: "fs", User: "jjfs", Store: "cryptfs", Files: gitJJ}, want: StorageChoice{Backend: "fs", Record: "fs"}},

		// 3. user-level config
		{name: "user jjfs", in: StorageInputs{User: "jjfs", Store: "jjfs", Files: gitJJ}, want: StorageChoice{Backend: "jjfs", Record: "jjfs"}},
		{name: "user jjfs without .jj", in: StorageInputs{User: "jjfs", Store: "jjfs", Files: git}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},
		{name: "user jjfs without any files", in: StorageInputs{User: "jjfs", Store: "jjfs"}, want: StorageChoice{Backend: "fs", Record: AutoStorage}},
		{name: "user jjfs, recorded git", in: StorageInputs{Recorded: "gitfs", User: "jjfs", Files: gitJJ}, want: StorageChoice{Backend: "jjfs", Record: "jjfs"}},
		{name: "user jjfs wins over the store config", in: StorageInputs{User: "jjfs", Store: "fs", Files: gitJJ}, want: StorageChoice{Backend: "jjfs", Record: "jjfs"}},
		{name: "user fs over git", in: StorageInputs{User: "fs", Store: "fs", Files: git}, want: StorageChoice{Backend: "fs", Record: "fs"}},
		{name: "user fs, recorded git", in: StorageInputs{Recorded: "gogit", User: "fs", Files: git}, want: StorageChoice{Backend: "fs", Record: "gogit"}},
		{name: "user fs, recorded auto", in: StorageInputs{Recorded: AutoStorage, User: "fs", Files: git}, want: StorageChoice{Backend: "fs", Record: AutoStorage}},
		{name: "user git does not hide cryptfs", in: StorageInputs{User: "gitfs", Store: "gitfs", Files: crypt}, want: StorageChoice{Backend: "cryptfs", Record: "cryptfs"}},
		{name: "user cryptfs without mapping", in: StorageInputs{User: "cryptfs", Store: "cryptfs", Files: git}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},

		// 4. fossil checkout with git or jj metadata
		{name: "mixed", in: StorageInputs{Files: fossilGit}, wantErr: "mixed"},
		{name: "mixed, recorded git", in: StorageInputs{Recorded: "gitfs", Files: fossilGit}, wantErr: "mixed"},
		{name: "mixed, store config git", in: StorageInputs{Store: "gogit", Files: fossilGit}, wantErr: "mixed"},
		{name: "mixed, store config fossilfs", in: StorageInputs{Store: "fossilfs", Files: fossilJJ}, wantErr: "mixed"},
		{name: "mixed, user git", in: StorageInputs{User: "gogit", Store: "gogit", Files: fossilGit}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},
		{name: "mixed, user git without .git", in: StorageInputs{User: "gitfs", Store: "gitfs", Files: fossilJJ}, wantErr: "mixed"},
		{name: "mixed, user fossilfs", in: StorageInputs{User: "fossilfs", Store: "fossilfs", Files: fossilJJ}, want: StorageChoice{Backend: "fossilfs", Record: "fossilfs"}},
		{name: "mixed, user jjfs", in: StorageInputs{User: "jjfs", Store: "jjfs", Files: fossilJJ}, want: StorageChoice{Backend: "jjfs", Record: "jjfs"}},

		// 5. first use with a store config
		{name: "store jjfs over git", in: StorageInputs{Store: "jjfs", Files: gitJJ}, wantErr: "gitfs"},
		{name: "store jjfs without .jj", in: StorageInputs{Store: "jjfs", Files: git}, wantErr: "gitfs"},
		{name: "store fs over git", in: StorageInputs{Store: "fs", Files: git}, wantErr: "gitfs"},
		{name: "store cryptfs without mapping", in: StorageInputs{Store: "cryptfs", Files: git}, wantErr: "gitfs"},
		{name: "store fossilfs over jj", in: StorageInputs{Store: "fossilfs", Files: jj}, wantErr: "jjfs"},
		{name: "store fs, user git", in: StorageInputs{User: "gitfs", Store: "fs", Files: git}, wantErr: "gitfs"},
		{name: "store fs, user jjfs without .jj", in: StorageInputs{User: "jjfs", Store: "fs", Files: git}, wantErr: "gitfs"},
		{name: "store jjfs matches the files", in: StorageInputs{Store: "jjfs", Files: jj}, want: StorageChoice{Backend: "jjfs", Record: "jjfs"}},
		{name: "store cryptfs matches the files", in: StorageInputs{Store: "cryptfs", Files: crypt}, want: StorageChoice{Backend: "cryptfs", Record: "cryptfs"}},
		{name: "store fossilfs matches the files", in: StorageInputs{Store: "fossilfs", Files: fossil}, want: StorageChoice{Backend: "fossilfs", Record: "fossilfs"}},
		{name: "store fs matches the files", in: StorageInputs{Store: "fs"}, want: StorageChoice{Backend: "fs", Record: "fs"}},
		{name: "store git", in: StorageInputs{Store: "gogit", Files: gitJJ}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},
		{name: "store git without .git", in: StorageInputs{Store: "gitfs"}, want: StorageChoice{Backend: "fs", Record: AutoStorage}},
		{name: "store config is ignored after the first use", in: StorageInputs{Recorded: AutoStorage, Store: "fs", Files: git}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},
		{name: "store config is ignored with a git record", in: StorageInputs{Recorded: "gitfs", Store: "jjfs", Files: gitJJ}, want: StorageChoice{Backend: "gitfs", Record: "gitfs"}},

		// 6. files
		{name: "no files", want: StorageChoice{Backend: "fs", Record: AutoStorage}},
		{name: "git", in: StorageInputs{Files: git}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},
		{name: "git wins over jj", in: StorageInputs{Files: gitJJ}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},
		{name: "jj", in: StorageInputs{Files: jj}, want: StorageChoice{Backend: "jjfs", Record: "jjfs"}},
		{name: "fossil", in: StorageInputs{Files: fossil}, want: StorageChoice{Backend: "fossilfs", Record: "fossilfs"}},
		{name: "cryptfs wins over git", in: StorageInputs{Files: crypt}, want: StorageChoice{Backend: "cryptfs", Record: "cryptfs"}},
		{name: "recorded git, cryptfs files", in: StorageInputs{Recorded: "gitfs", Files: crypt}, want: StorageChoice{Backend: "cryptfs", Record: "cryptfs"}},
		{name: "recorded auto, cryptfs files", in: StorageInputs{Recorded: AutoStorage, Files: crypt}, want: StorageChoice{Backend: "cryptfs", Record: "cryptfs"}},
		{name: "recorded auto, git appears", in: StorageInputs{Recorded: AutoStorage, Files: git}, want: StorageChoice{Backend: "gitfs", Record: AutoStorage}},
		{name: "recorded git, .git is gone", in: StorageInputs{Recorded: "gogit"}, want: StorageChoice{Backend: "fs", Record: "gogit"}},
		{name: "unknown record", in: StorageInputs{Recorded: "nope", Store: "fs", Files: git}, want: StorageChoice{Backend: "gitfs", Record: "nope"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SelectStorage(tc.in)

			var mismatch *StorageMismatchError
			switch tc.wantErr {
			case "":
				require.NoError(t, err)
			case "mixed":
				require.ErrorIs(t, err, ErrMixedCheckout)
			default:
				require.ErrorAs(t, err, &mismatch)
				assert.Equal(t, tc.wantErr, mismatch.Files, "backend the files select")
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
