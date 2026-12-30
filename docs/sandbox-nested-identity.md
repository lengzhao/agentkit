# Nested subprocess sandboxes

`sandbox/bwrap.config.preserveIdentity: true` preserves the calling process's
UID/GID rather than mapping it to namespace UID/GID 0. The default remains false.
Use it for programs such as Codex that create another user namespace for tools.
Mapping the outer caller to UID 0 with no capabilities can prevent the inner
bubblewrap from writing its UID map on Linux.

The option requires a non-root caller, usable user/PID/mount namespaces, and
bubblewrap's native `--remount-ro`. Initialization fails closed on any missing
requirement, including `mode: auto` and `failIfUnavailable: false`. `mode: off`
is rejected with this option. It does not retain capabilities, disable the inner
sandbox, or change approvals. Existing default identity/remount behavior is
unchanged when omitted.

When using multiple sandbox instances, give each a different `tmpBase`: each
instance owns startup cleanup of that directory. Check programs that resolve
home through `/etc/passwd` (not `$HOME`), especially SSH: mappings to `/root/.ssh`
only serve namespace UID 0. Configure the preserved user's passwd home instead.
The HOME, tenant view, binds, and masks otherwise follow the same configuration.

Validate in the actual Linux image using real bubblewrap and the actual binary
bundled by the adapter. A standalone CLI version can differ from the adapter's.
Run `scripts/test.sh unit` and Linux `scripts/test.sh sysint`; the nested test
requires a non-root runner. This startup compatibility check does not establish
application tenant/account/environment isolation or approval correctness.
