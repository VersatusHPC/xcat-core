#!/usr/bin/env perl
# On Debian and Ubuntu, a new installation of isc-dhcp-server must leave its units
# disabled when xCAT installs it.
#
# The isc-dhcp-server postinst enables its units through "systemctl preset" on the first
# installation, and starts only the units that are enabled. dhcpd has no subnet until
# makedhcp writes one, so a started dhcpd and dhcpd6 exit and their units stay failed.
#
# The preset files that the xCAT debs install are the artifact here, so they are read
# and evaluated with the systemd preset rules rather than executed.
use strict;
use warnings;

use File::Basename qw(basename);
use File::Slurper qw(read_lines);
use FindBin;
use lib "$FindBin::Bin/../lib";
use Test::More;

use XCAT::Test::File qw(repo_path);

#---

=head3 shipped_presets

    Descriptions: Read every debian/install file of the tree and return the source files
                  that a package installs into a systemd system-preset directory.
    Arguments:    none
    Returns:      a list of absolute paths

=cut

#---
sub shipped_presets {
    my $root = repo_path('.');
    my @presets;
    foreach my $install ( glob("$root/*/debian/install") ) {
        my $pkgdir = $install;
        $pkgdir =~ s{/debian/install\z}{};
        foreach my $line ( read_lines($install) ) {
            next if $line =~ /^\s*(?:#|$)/;
            my ( $src, $dest ) = split ' ', $line;
            next unless defined($dest) && $dest =~ m{\A/?(?:usr/)?lib/systemd/system-preset/?\z};
            push @presets, glob("$pkgdir/$src");
        }
    }
    return @presets;
}

#---

=head3 preset_action

    Descriptions: Evaluate a unit name against preset files with the systemd rules: the
                  files are read in the order of their file names, the first matching
                  line wins, and a unit that no line matches is enabled.
    Arguments:    $unit    - the unit name, e.g. isc-dhcp-server.service
                  @presets - the preset files
    Returns:      'enable' or 'disable'

=cut

#---
sub preset_action {
    my ( $unit, @presets ) = @_;
    foreach my $file ( sort { basename($a) cmp basename($b) } @presets ) {
        foreach my $line ( read_lines($file) ) {
            next unless $line =~ /^\s*(enable|disable)\s+(\S+)/;
            my ( $action, $pattern ) = ( $1, $2 );
            ( my $re = quotemeta($pattern) ) =~ s/\\\*/.*/g;
            $re =~ s/\\\?/./g;
            return $action if $unit =~ /\A$re\z/;
        }
    }
    return 'enable';
}

my @presets = shipped_presets();

foreach my $unit (qw(isc-dhcp-server.service isc-dhcp-server6.service)) {
    is( preset_action( $unit, @presets ), 'disable',
        "the xCAT debs leave $unit disabled on its first installation" );
}

# A preset that disables every unit would also keep the services xCAT needs from starting.
foreach my $unit (qw(xcatd.service apache2.service)) {
    is( preset_action( $unit, @presets ), 'enable',
        "the xCAT debs leave $unit to its default preset" );
}

done_testing();
