#!/usr/bin/env perl
# On Ubuntu 22.04, isc-dhcp-server must not start before makedhcp enables it.
#
# The jammy isc-dhcp-server postinst runs "update-rc.d isc-dhcp-server defaults", then
# "invoke-rc.d isc-dhcp-server start". invoke-rc.d starts a unit that has an rc.d start
# link, so 80-xcat.preset does not stop dhcpd there. Only a unit condition can.
#
# The drop-ins that the xCAT debs install are the artifact here, so their conditions are
# read and evaluated against a scratch root rather than executed by systemd.
use strict;
use warnings;

use File::Path qw(make_path);
use File::Slurper qw(read_lines write_text);
use File::Temp qw(tempdir);
use FindBin;
use lib "$FindBin::Bin/../lib";
use Test::More;

use XCAT::Test::File qw(debian_installed_files);

my $unit = 'isc-dhcp-server.service';

#---

=head3 conditions_hold

    Descriptions: Evaluate the [Unit] conditions of drop-in files with the systemd rules:
                  every plain condition must hold, and when triggering conditions ("|")
                  exist, one of them must hold. Paths resolve below a root directory.
    Arguments:    $root    - the directory that stands for /
                  @dropins - the drop-in files
    Returns:      1 if systemd starts the unit, 0 if it skips the unit

=cut

#---
sub conditions_hold {
    my ( $root, @dropins ) = @_;
    my ( $plain_ok, $any_trigger, $trigger_ok ) = ( 1, 0, 0 );
    foreach my $file (@dropins) {
        my $section = '';
        foreach my $line ( read_lines($file) ) {
            next if $line =~ /^\s*(?:[#;]|$)/;
            if ( $line =~ /^\s*\[(\w+)\]/ ) { $section = $1; next; }
            next unless $section eq 'Unit' && $line =~ /^\s*(Condition\w+)\s*=\s*(.*?)\s*$/;
            my ( $key, $value ) = ( $1, $2 );
            die "$file: no evaluator for $key" unless $key eq 'ConditionPathExists';
            my $trigger = $value =~ s/^\|//;
            my $negate  = $value =~ s/^!//;
            my $result = ( -e "$root$value" ) ? 1 : 0;
            $result = 1 - $result if $negate;
            if ($trigger) { $any_trigger = 1; $trigger_ok ||= $result; }
            else          { $plain_ok &&= $result; }
        }
    }
    return ( $plain_ok && ( !$any_trigger || $trigger_ok ) ) ? 1 : 0;
}

my @dropins = debian_installed_files(qr{\A/?(?:usr/)?lib/systemd/system/\Q$unit\E\.d/?\z});

my $root = tempdir( CLEANUP => 1 );

# State after the postinst: the rc.d link exists and the preset left the unit disabled.
make_path("$root/etc/rc2.d");
symlink( '../init.d/isc-dhcp-server', "$root/etc/rc2.d/S01isc-dhcp-server" )
  or die "symlink: $!";
is( conditions_hold( $root, @dropins ), 0,
    "systemd skips $unit while the unit is disabled, even with an rc.d start link" );

# State after makedhcp: "systemctl enable" adds the unit to multi-user.target.
make_path("$root/etc/systemd/system/multi-user.target.wants");
write_text( "$root/etc/systemd/system/multi-user.target.wants/$unit", '' );
is( conditions_hold( $root, @dropins ), 1,
    "systemd starts $unit once the unit is enabled" );

done_testing();
