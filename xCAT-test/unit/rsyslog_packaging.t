#!/usr/bin/env perl
# The MN and each service node receive the syslog of their nodes into computes.log and write
# cluster.log through /etc/rsyslog.d/xcat-*.conf. A Leap 16 node installs no syslog daemon by
# default, so xCAT and xCATsn have to require rsyslog.
#
# The manifests are the artifact here, so they are read rather than executed.
use strict;
use warnings;

use File::Slurper qw(read_text);
use File::Spec;
use FindBin;
use Test::More;

my $root = File::Spec->catdir( $FindBin::Bin, '..', '..' );

for my $spec (qw(xCAT/xCAT.spec xCATsn/xCATsn.spec)) {
    my $text = read_text( File::Spec->catfile( $root, split m{/}, $spec ) );
    like( $text, qr{^Requires:\s*rsyslog\s*$}m, "$spec requires rsyslog" );
}

done_testing();
