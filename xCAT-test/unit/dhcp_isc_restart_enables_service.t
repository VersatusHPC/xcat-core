#!/usr/bin/env perl
# makedhcp must leave the ISC DHCP service enabled when it restarts it.
#
# On Debian and Ubuntu the xCAT debs keep isc-dhcp-server disabled until makedhcp writes a
# subnet. A management node that reboots after makedhcp then has no DHCP server unless
# makedhcp enabled the unit. The Kea backend already enables the units it restarts.
use strict;
use warnings;

use FindBin;
use lib "$FindBin::Bin/../../xCAT-server/lib";
use lib "$FindBin::Bin/../../xCAT-server/lib/perl";
use lib "$FindBin::Bin/../../perl-xCAT";

use Test::More;

$ENV{XCATCFG} ||= 'SQLite:/tmp';

my $source_dhcp_plugin = "$FindBin::Bin/../../xCAT-server/lib/xcat/plugins/dhcp.pm";
if ( -f $source_dhcp_plugin ) {
    require $source_dhcp_plugin;
} else {
    require xCAT_plugin::dhcp;
}

my @calls;
{
    no warnings 'redefine';
    local *xCAT::Utils::enableservice  = sub { push @calls, "enable $_[1]";  return 0 };
    local *xCAT::Utils::restartservice = sub { push @calls, "restart $_[1]"; return 0 };
    # restart_dhcpd changes the mode of dhcpd.conf on Debian and Ubuntu only.
    local $xCAT_plugin::dhcp::distro = 'rhels9';

    is( xCAT_plugin::dhcp::restart_dhcpd(), 0, 'restart_dhcpd answers the restart status' );
}

ok( ( grep { $_ eq 'enable dhcp' } @calls ), 'restart_dhcpd enables the dhcp service' )
  or diag( 'calls: ' . join( ', ', @calls ) );
ok( ( grep { $_ eq 'restart dhcp' } @calls ), 'restart_dhcpd restarts the dhcp service' )
  or diag( 'calls: ' . join( ', ', @calls ) );

done_testing();
