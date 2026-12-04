# kmod-cachefiles: installs the patched cachefiles.ko for every installed
# kernel that this repository has a build for, and keeps doing so as new
# kernels and builds arrive. Its dnf plugin (kmod_cachefiles.py) holds back
# new kernels until their build is published.
#
# This is a template: scripts/publish.sh fills in @RELEASE@, which grows
# when the package changes, and one
#   Requires: (kmod-cachefiles-<uname -r> if kernel-uname-r = <uname -r>)
# line per kernel in the repository, and builds it for each architecture.

Name:           kmod-cachefiles
Version:        2
Release:        @RELEASE@
Summary:        Patched cachefiles.ko for every installed AlmaLinux kernel
License:        Apache-2.0
URL:            @URL@
Source0:        kmod_cachefiles.py
Source1:        kmod_cachefiles.conf
Source2:        LICENSE
BuildRequires:  python3-rpm-macros
Requires:       python3-dnf
@REQUIRES@

%description
Pulls in kmod-cachefiles-<kernel> for each installed kernel that has one in
this repository, so the patched cachefiles.ko is used instead of the
kernel's own. Its dnf plugin holds back each new kernel until the repository
has built the module for it, then dnf upgrade installs both together.

%install
install -D -m 0644 %{SOURCE0} %{buildroot}%{python3_sitelib}/dnf-plugins/kmod_cachefiles.py
install -D -m 0644 %{SOURCE1} %{buildroot}%{_sysconfdir}/dnf/plugins/kmod_cachefiles.conf
cp -p %{SOURCE2} LICENSE

%posttrans
# Warn about the kernel running now and the one booted next (the newest).
running=$(uname -r)
newest=$(ls /lib/modules 2>/dev/null | sort -V | tail -n 1)
for k in $(printf '%s\n' "$running" "$newest" | sort -u); do
    if [ -d "/lib/modules/$k/kernel/fs/cachefiles" ] &&
       [ ! -e "/lib/modules/$k/extra/cachefiles/cachefiles.ko" ]; then
        echo "kmod-cachefiles: kernel $k has no patched cachefiles.ko yet and loads AlmaLinux's own." >&2
    fi
done

%files
%license LICENSE
%config(noreplace) %{_sysconfdir}/dnf/plugins/kmod_cachefiles.conf
%{python3_sitelib}/dnf-plugins/kmod_cachefiles.py
%{python3_sitelib}/dnf-plugins/__pycache__/kmod_cachefiles.*
