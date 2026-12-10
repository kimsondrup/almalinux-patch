# cachefiles-dkms: the patched cachefiles.ko, built on the machine by dkms
# from AlmaLinux's own kernel source, for those who would rather not install
# a module we built. It holds our patches and the scripts that build the
# module (dkms/build.sh), nothing built.
#
# In the repository, rpm/cachefiles-dkms.spec is a template:
# scripts/build-dkms.sh fills in the version, which grows when the package
# changes, and the URL, and builds the package and its source RPM from
# Source0, the package's /usr/src directory. The source RPM builds the
# package again, with changes of one's own: the README says how.

Name:           cachefiles-dkms
Version:        @VERSION@
Release:        1
Summary:        Patched cachefiles.ko, built by dkms from AlmaLinux's kernel source
# the patches have the license of the kernel file they change, the scripts
# the repository's (README.md: License)
License:        GPL-2.0-or-later AND Apache-2.0
URL:            @URL@
Source0:        cachefiles-%{version}.tar.gz
BuildArch:      noarch
Requires:       dkms
# what build.sh runs, besides what dkms needs to build any module
Requires:       dnf-command(download)
Requires:       rpm-build
Requires:       cpio
Requires:       xz
Requires:       git-core
Requires:       patch
Requires:       kmod
# kmod-cachefiles puts our binary module beside the one dkms builds
Conflicts:      kmod-cachefiles

%description
The cachefiles kernel module of each installed AlmaLinux 9 kernel, with our
patches, built on this machine by dkms. For each kernel, dkms downloads the
kernel's source RPM from AlmaLinux, checks AlmaLinux's signature, proves
that its fs/cachefiles is the source of the kernel's own cachefiles.ko,
applies the patches and builds the module, which dkms signs with its own
key. Kernels installed later get the module the same way.

%prep
# applies the PatchN: lines one adds, to the tarball's tree
%autosetup -p1 -n cachefiles-%{version}

%install
mkdir -p %{buildroot}%{_usrsrc}
cp -a . %{buildroot}%{_usrsrc}/cachefiles-%{version}

%files
%{_usrsrc}/cachefiles-%{version}

%posttrans
# After every package of the transaction is in, kernel-devel among them:
# build the module for each installed kernel. dkms builds it for the
# kernels installed later itself (dkms.conf: AUTOINSTALL).
if [ -z "$(dkms status -m cachefiles -v %{version})" ]; then
    dkms add -m cachefiles -v %{version} || :
fi
for dir in /lib/modules/*/; do
    [ -d "${dir}kernel/fs/cachefiles" ] || continue
    dkms install -m cachefiles -v %{version} -k "$(basename "$dir")" || :
done

%preun
# Take this version's module out of every kernel, on an upgrade too: the
# new version's posttrans, which runs after this, builds its own from the
# source build.sh kept, without the network.
dkms remove -m cachefiles -v %{version} --all || :

%postun
# The source build.sh keeps, once the package is gone, and not on an upgrade.
if [ "$1" -eq 0 ]; then
    rm -rf /var/cache/cachefiles-dkms
fi
