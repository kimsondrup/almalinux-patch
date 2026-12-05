# cachefiles.ko for one AlmaLinux kernel, with the patches in patches/ (or
# its release's backport, see scripts/lib.sh: patch_dir).
#
# This is a template. scripts/make-srpm.sh fills in the @...@ fields and adds
# a Patch line for each of the kernel's patches, then builds the source RPM. That
# source RPM stands on its own: on a machine with the matching kernel-devel,
#   rpmbuild --rebuild cachefiles-kmod-<version>-<release>.src.rpm
# builds the module again.
#
# To sign the module for Secure Boot, give the key and certificate:
#   --define "kmod_sign_key /path/key.pem" --define "kmod_sign_cert /path/cert.pem"
# or a command that signs it in place (the workflow uses kmod-sign, which
# signs with a key it never holds; see signing/):
#   --define "kmod_sign_cmd /path/kmod-sign module"

%global kver    @KVER@
%global pkgrel  @PKGREL@
%global kuname  %{kver}.%{_target_cpu}
%global kdir    %{_usrsrc}/kernels/%{kuname}
%global moddir  /lib/modules/%{kuname}/extra/cachefiles

# The module is stripped in %%install; no debuginfo package.
%global debug_package %{nil}

# Sign the module after rpm's own post-install steps, as kernel.spec does:
# brp-strip-lto rewrites ELF objects such as kernel modules, which would drop
# a signature added in %%install.
%if 0%{?kmod_sign_cmd:1}
%define __spec_install_post \
  %{?__debug_package:%{__debug_install_post}} \
  %{__arch_install_post} \
  %{__os_install_post} \
  %{kmod_sign_cmd} %{buildroot}%{moddir}/cachefiles.ko \
%{nil}
%else
%if 0%{?kmod_sign_key:1}
%define __spec_install_post \
  %{?__debug_package:%{__debug_install_post}} \
  %{__arch_install_post} \
  %{__os_install_post} \
  %{kdir}/scripts/sign-file "$(awk -F'"' '/^CONFIG_MODULE_SIG_HASH=/ {print $2}' %{kdir}/.config)" %{kmod_sign_key} %{kmod_sign_cert} %{buildroot}%{moddir}/cachefiles.ko \
%{nil}
%endif
%endif

Name:           cachefiles-kmod
Version:        @KBASE@
Release:        @KREL@.%{pkgrel}
Summary:        Patched cachefiles.ko for the AlmaLinux kernel %{kver}
License:        GPL-2.0-only
URL:            @URL@
# fs/cachefiles and COPYING from the AlmaLinux kernel source RPM of the same
# version, with AlmaLinux's own kernel patches applied (see make-srpm.sh).
Source0:        cachefiles-%{kver}.tar.xz
@PATCHES@

ExclusiveArch:  x86_64 aarch64
BuildRequires:  kernel-devel-uname-r = %{kuname}
BuildRequires:  gcc
BuildRequires:  make
BuildRequires:  elfutils-libelf-devel
BuildRequires:  binutils

%description
The cachefiles kernel module from the AlmaLinux kernel %{kver},
with these patches:
@PATCH_SUBJECTS@

%package -n kmod-cachefiles-%{kuname}
Summary:        Patched cachefiles.ko for kernel %{kuname}
# rpm's generated kernel symbol requirements cover symbols outside the kABI
# stablelist, which no package provides. The module is built for exactly one
# kernel instead, so it requires that kernel.
AutoReqProv:    no
Requires:       kernel-uname-r = %{kuname}
Requires:       kernel-modules-core-uname-r = %{kuname}
Requires(post): kmod
Requires(postun): kmod

%description -n kmod-cachefiles-%{kuname}
The cachefiles kernel module from the AlmaLinux kernel %{kver},
with these patches:
@PATCH_SUBJECTS@

It installs %{moddir}/cachefiles.ko.
depmod prefers modules in extra/ over the kernel's own, so this module is
loaded instead of the cachefiles.ko in kernel-modules-core.

%prep
%autosetup -p1 -n cachefiles-%{kver}

%build
# Without the prefix map, the build directory would be in the module's
# source file names, and two builds of the same source would differ.
%make_build -C %{kdir} M=$PWD/fs/cachefiles KCFLAGS="-ffile-prefix-map=$PWD/=" modules

%install
install -D -m 0644 fs/cachefiles/cachefiles.ko %{buildroot}%{moddir}/cachefiles.ko
strip --strip-debug %{buildroot}%{moddir}/cachefiles.ko

# Until the kernel's own scriptlets have run there is no modules.dep, and
# they run depmod themselves.
%post -n kmod-cachefiles-%{kuname}
if [ -e /lib/modules/%{kuname}/modules.dep ]; then
    /usr/sbin/depmod -a %{kuname} || :
fi

%postun -n kmod-cachefiles-%{kuname}
if [ -e /lib/modules/%{kuname}/modules.dep ]; then
    /usr/sbin/depmod -a %{kuname} || :
fi

%files -n kmod-cachefiles-%{kuname}
%license COPYING
%dir %{moddir}
%{moddir}/cachefiles.ko
