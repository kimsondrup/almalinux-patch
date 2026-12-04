# kmod_cachefiles: dnf plugin of the kmod-cachefiles package.
#
# Holds back each new AlmaLinux kernel until the kmod-cachefiles repository
# has built the patched cachefiles.ko for it, so dnf never installs a kernel
# that would boot with AlmaLinux's own, unpatched module.
#
# A kernel build is ready when a kmod-cachefiles-<version>.<arch> package for
# it is installed or in an enabled repository. Until then every package built
# from that kernel's source RPM (kernel, kernel-core, kernel-modules,
# kernel-devel, kernel-headers, perf, ...) is hidden from dnf. The rest of an
# upgrade goes ahead, and the kernel is installed together with its module by
# the first upgrade after the module is published. Kernel builds that are
# already installed are never hidden.
#
# rpm has no way to say "only install this kernel together with a module that
# does not exist yet": a Conflicts on the newer kernel makes the whole
# upgrade fail, since dnf insists on the newest kernel (best=True).
#
# Install a held-back kernel anyway with
#   dnf --disableplugin=kmod_cachefiles upgrade
# and turn the plugin off with enabled=0 in /etc/dnf/plugins/kmod_cachefiles.conf.
# dnf and dnf-automatic use it; PackageKit (Cockpit, GNOME Software) does not.

import functools
import logging

import dnf

logger = logging.getLogger('dnf.plugin')

KMOD_PREFIX = 'kmod-cachefiles-'


def kernel_build(sourcerpm):
    """'kernel-5.14.0-741.29.1.el9_9.src.rpm' -> '5.14.0-741.29.1.el9_9'"""
    if not sourcerpm or not sourcerpm.endswith('.src.rpm'):
        return None
    parts = sourcerpm[:-len('.src.rpm')].rsplit('-', 2)
    if len(parts) != 3 or parts[0] != 'kernel':
        return None
    return parts[1] + '-' + parts[2]


class KmodCachefiles(dnf.Plugin):
    name = 'kmod_cachefiles'

    def sack(self):
        sack = self.base.sack
        arch = self.base.conf.substitutions['basearch']

        ready = set()
        for pkg in sack.query().filter(name__glob=KMOD_PREFIX + '*'):
            kver, _, karch = pkg.name[len(KMOD_PREFIX):].rpartition('.')
            if karch == arch:
                ready.add(kver)

        kernels = sack.query().filter(provides='kernel-uname-r')
        installed = {kernel_build(p.sourcerpm) for p in kernels.installed()}
        installed.discard(None)
        held = {}
        for pkg in kernels.available():
            build = kernel_build(pkg.sourcerpm)
            if build and build not in ready and build not in installed:
                held[build] = pkg.sourcerpm
        if not held:
            return
        sack.add_excludes(sack.query().available().filter(sourcerpm=sorted(held.values())))

        # Only mention the kernels an upgrade would otherwise install.
        key = functools.cmp_to_key(sack.evr_cmp)
        newest = max(installed, key=key, default=None)
        for build in sorted(held, key=key):
            if newest is None or sack.evr_cmp(build, newest) > 0:
                logger.warning(
                    'kmod-cachefiles: kernel %s is held back until '
                    'kmod-cachefiles-%s.%s is published '
                    '(dnf --disableplugin=kmod_cachefiles installs it anyway)',
                    build, build, arch)
