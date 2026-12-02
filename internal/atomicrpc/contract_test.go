package atomicrpc_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb"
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
	require.NotNil(t, setuppb.NewSetupServiceClient(nil))
}

// TestSetupServiceIsGenerated checks that buf.gen.yaml put atomicd's setup
// service into its own package, setuppb, under its own proto package (§12.2).
func TestSetupServiceIsGenerated(t *testing.T) {
	t.Parallel()
	for _, name := range []protoreflect.FullName{
		"atomicd.setup.v1.SetupService.GetSetupState",
		"atomicd.setup.v1.SetupService.ListWorkspaces",
		"atomicd.setup.v1.SetupService.ListProjects",
		"atomicd.setup.v1.SetupService.ListRemoteViews",
		"atomicd.setup.v1.SetupService.StartClone",
	} {
		desc, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
		require.NoError(t, err, name)
		_, ok := desc.(protoreflect.MethodDescriptor)
		require.Truef(t, ok, "%s is a %T, not a method", name, desc)
	}
	require.Equal(t, "atomicd/setup/v1/setup.proto", setuppb.File_atomicd_setup_v1_setup_proto.Path())
	require.Equal(t, protoreflect.FullName("atomicd.setup.v1"), setuppb.File_atomicd_setup_v1_setup_proto.Package())
}
