package atomicrpc_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
)

func TestContractHasEveryAllowedMethod(t *testing.T) {
	t.Parallel()
	// The sidecar's method allowlist, sidecar design §3.3, by full protobuf
	// name.
	allowedMethods := []protoreflect.FullName{
		"atomic.DaemonService.Health",
		"atomic.DaemonService.GetCapabilities",
		"atomic.DaemonService.ResolveRepository",
		"atomic.RepositoryQueryService.Status",
		"atomic.RepositoryQueryService.GetChange",
		"atomic.RepositoryMutationService.Record",
		"atomic.ViewService.ListViews",
		"atomic.ViewService.CreateView",
		"atomic.ViewService.SwitchView",
		"atomic.SyncService.ListRemotes",
		"atomic.SyncService.PushChanges",
	}
	require.Len(t, allowedMethods, 11)
	for _, name := range allowedMethods {
		t.Run(string(name), func(t *testing.T) {
			t.Parallel()
			desc, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
			require.NoError(t, err)
			method, ok := desc.(protoreflect.MethodDescriptor)
			require.Truef(t, ok, "%s is a %T, not a method", name, desc)
			require.Equal(t, name, method.FullName())
		})
	}
}

func TestGeneratedClientsExist(t *testing.T) {
	t.Parallel()
	require.NotNil(t, atomicpb.NewDaemonServiceClient(nil))
	require.NotNil(t, atomicpb.NewRepositoryQueryServiceClient(nil))
	require.NotNil(t, atomicpb.NewRepositoryMutationServiceClient(nil))
	require.NotNil(t, atomicpb.NewViewServiceClient(nil))
	require.NotNil(t, atomicpb.NewSyncServiceClient(nil))
}
