# The compiled module names the types and attributes of the selinux-policy-devel
# it was built against, and semodule refuses it on a base policy that does not
# declare all of them. So each release gets its own package, built against the
# first minor of that release, and dnf picks the one whose policy range matches
# the node. policy_next is the first version of the next release.
%if 0%{?rhel} == 8
%global selinux_flavor el8
%global policy_next 34
%endif
%if 0%{?rhel} == 9
%global selinux_flavor el9
%global policy_next 40
%endif
%if 0%{?rhel} == 10
%global selinux_flavor el10
%endif
%if 0%{?suse_version} >= 1600
%global selinux_flavor leap16
%endif
%{!?selinux_flavor:%{error:xCAT-selinux has no package for this build target}}

Summary: SELinux policy module for the xCAT management and service nodes
Name: xCAT-selinux-%{selinux_flavor}
Version: %{?version:%{version}}%{!?version:%(cat Version)}
Release: %{?release:%{release}}%{!?release:%(cat Release)}
Epoch: 4
License: EPL
Group: Applications/System
Source: xCAT-selinux-%{version}.tar.gz
Packager: IBM Corp.
Vendor: IBM Corp.
Distribution: %{?_distribution:%{_distribution}}%{!?_distribution:%{_vendor}}
BuildRoot: /var/tmp/%{name}-%{version}-%{release}-root
BuildArch: noarch

BuildRequires: selinux-policy-devel
BuildRequires: bzip2
# xCAT-server and xCATsn require xCAT-selinux by this name.
Provides: xCAT-selinux = %{epoch}:%{version}-%{release}
Obsoletes: xCAT-selinux < %{epoch}:%{version}-%{release}
# selinux-policy-devel defines _selinux_policy_version. An SRPM build can run
# without it, and %build stops a binary build that has no floor.
%{?_selinux_policy_version:Requires: selinux-policy-targeted >= %{_selinux_policy_version}}
%{?policy_next:Requires: selinux-policy-targeted < %{policy_next}}
Requires(pre): libselinux-utils
Requires(post): policycoreutils
Requires(post): libselinux-utils
Requires(posttrans): policycoreutils
Requires(posttrans): libselinux-utils

%description
xCAT-selinux labels /install for the services that read it, and lets httpd
serve /tftpboot and xcatws.cgi connect to xcatd. It does not change the
SELinux mode.

%prep
%setup -q -n xCAT-selinux

%build
if [ -z "%{?_selinux_policy_version}" ]; then
    echo "selinux-policy-devel does not define _selinux_policy_version" >&2
    exit 1
fi
make -f %{_datadir}/selinux/devel/Makefile xcat.pp
bzip2 -9 xcat.pp

%install
rm -rf $RPM_BUILD_ROOT
mkdir -p $RPM_BUILD_ROOT%{_datadir}/selinux/packages/targeted
install -m 0644 xcat.pp.bz2 $RPM_BUILD_ROOT%{_datadir}/selinux/packages/targeted/

%files
%defattr(-,root,root)
%{_datadir}/selinux/packages/targeted/xcat.pp.bz2

%pre
%selinux_relabel_pre -s targeted

%post
# %selinux_modules_install ends semodule with "|| :" on EL9 and later, so a
# module the base policy refuses installed as a success. The same steps,
# without it: a refused module fails this scriptlet.
if [ -e /etc/selinux/config ]; then
    . /etc/selinux/config
fi
if [ "${SELINUXTYPE}" = "targeted" ]; then
    semodule -n -s targeted -X 200 -i %{_datadir}/selinux/packages/targeted/xcat.pp.bz2 || exit 1
    if selinuxenabled; then
        load_policy || exit 1
    fi
fi

%preun
# %pre does not run on an erase, and %postun needs the snapshot to find the
# files whose context the removed module defined.
%selinux_relabel_pre -s targeted

%postun
%selinux_modules_uninstall -s targeted xcat
if [ $1 -eq 0 ]; then
%selinux_relabel_post -s targeted
fi

%posttrans
%selinux_relabel_post -s targeted
if selinuxenabled && [ -d /install ]; then
    restorecon -R /install || :
fi
# An upgrade does not relabel a directory that already exists, so a path whose
# label predates its packaging keeps it. Relabel the product tree as well.
if selinuxenabled && [ -d /opt/xcat ]; then
    restorecon -R /opt/xcat || :
fi
