#!/usr/bin/env perl
use strict;
use warnings;

use FindBin;
use File::Slurper qw(read_lines);
use Test::More;

# xcat-dep builds xCAT-selinux for EL and Leap 16. Two specs make a management
# node or a service node pull it in, and they carry that scope here.

# A node that resolves this dependency on openEuler cannot install xCAT, because
# the package is no longer in the repository. openEuler defines %openEuler and
# no %rhel, so the condition must not name openEuler.
#
# xcat-dep builds xCAT-selinux, one package per release, at its own version. So
# the requirement is a floor, not the version of xCAT-server: a pin to
# %{version}-%{release} names a package that no repository carries.
my $root = "$FindBin::Bin/../..";
foreach my $pkg (qw(xCAT-server xCATsn)) {
    my @lines = read_lines("$root/$pkg/$pkg.spec");
    my ($index) = grep {
        $lines[$_] =~ /^Requires:\s*\(xCAT-selinux >= 4:2\.21\.0 if selinux-policy-targeted\)\s*$/
    } 0 .. $#lines;
    ok(defined $index, "$pkg requires xCAT-selinux when selinux-policy-targeted is installed");

    my $if = defined $index ? $lines[$index - 1] : '';
    like($if, qr/^%if\b/, "... behind a condition");
    like($if, qr/0%\{\?rhel\} >= 8/, "... that holds on EL 8 and later");
    unlike($if, qr/openEuler/i, "... and not on openEuler");
}

# Which builds make xCAT-server and xCATsn pull the module in: EL 8 and later,
# and Leap 16. The Leap 15 build serves Leap 42.3 too, whose rpm 4.11 cannot
# read a rich dependency, so that build must not carry it.
subtest 'the requirement reaches EL and Leap 16 builds only' => sub {
    my $rpmspec = qx(command -v rpmspec 2>/dev/null);
    chomp($rpmspec);
    plan skip_all => 'rpmspec is required' unless $rpmspec && -x $rpmspec;
    my @builds = (
        [ 'EL 9',    "--define 'rhel 9'",                 1 ],
        [ 'Leap 16', "--define 'suse_version 1600'",      1 ],
        [ 'Leap 15', "--define 'suse_version 1500'",      0 ],
    );
    foreach my $pkg (qw(xCAT-server xCATsn)) {
        foreach my $build (@builds) {
            my ($name, $define, $want) = @$build;
            my @requires = qx($rpmspec -q --requires --target x86_64 --define 'version 2.20.0' --define 'release 1' --undefine rhel --undefine suse_version $define $root/$pkg/$pkg.spec 2>/dev/null);
            ok(scalar(@requires), "rpmspec reads $pkg.spec for $name");
            is(scalar(grep { /^\(xCAT-selinux >= 4:2\.21\.0 if selinux-policy-targeted\)$/ } @requires),
                $want, "$pkg built for $name " . ($want ? 'requires' : 'does not require') . ' xCAT-selinux');
        }
    }
};

done_testing();
