#!/usr/bin/env perl

# A service node mounts the tftpdir of its master over NFS and serves the iPXE node scripts from
# it over http. nodeset on the master rewrites a script in place. httpd on the service node takes
# the length of its reply from stat(), so an attribute cached by the NFS client sends the length
# of the old script.

use strict;
use warnings;

use FindBin;
use lib "$FindBin::Bin/../../perl-xCAT";

use File::Slurper qw(read_text);
use File::Temp qw(tempdir);
use Test::More;

use xCAT::FstabUtils;

# Return the options of a mount command or of an fstab line as a hash.
sub options_of {
    my ($opts) = @_;
    return { map { my ($k, $v) = split(/=/, $_, 2); ($k => $v) } split(/,/, $opts) };
}

sub mount_options {
    my ($cmd) = @_;
    my ($opts, $source, $target) = $cmd =~ /^mount -o (\S+) (\S+) (\S+)$/
      or return {};
    is("$source $target", 'mn:/tftpboot /tftpboot', 'the mount command mounts the tftpdir of the master');
    return options_of($opts);
}

my %mount = (
    'the mount'                  => mount_options(xCAT::FstabUtils::tftpdir_mount_command('mn', '/tftpboot', 0, 'disabled')),
    'the NFSv4 mount'            => mount_options(xCAT::FstabUtils::tftpdir_mount_command('mn', '/tftpboot', 1, 'disabled')),
    'the SELinux enforcing mount' => mount_options(xCAT::FstabUtils::tftpdir_mount_command('mn', '/tftpboot', 0, 'enforcing')),
);

# The fstab line that the service node gets, as update_file writes it.
my $fstab = tempdir(CLEANUP => 1) . '/fstab';
xCAT::FstabUtils::update_file($fstab, 'mn:/tftpboot', '/tftpboot', 'nfs', xCAT::FstabUtils::tftpdir_fstab_options());
my @line = split(' ', read_text($fstab));
is_deeply([ @line[ 0 .. 2 ] ], [ 'mn:/tftpboot', '/tftpboot', 'nfs' ], 'the fstab line is the tftpdir entry');
my %all = (%mount, 'the fstab entry' => options_of($line[3]));

# Regular files only. The directories keep their attribute cache, so a stat costs one GETATTR.
foreach my $what (sort keys %all) {
    is($all{$what}{acregmin}, '0', "$what of the tftpdir does not cache file attributes (acregmin=0)");
    is($all{$what}{acregmax}, '0', "$what of the tftpdir does not cache file attributes (acregmax=0)");
    ok(!exists $all{$what}{actimeo} && !exists $all{$what}{noac},
        "$what of the tftpdir keeps the directory attribute cache");
}

ok(exists $mount{'the mount'}{rw} && exists $mount{'the mount'}{nolock}, 'the mount of the tftpdir keeps rw and nolock');
is($mount{'the NFSv4 mount'}{vers}, '4', 'useNFSv4onAIX asks for NFS version 4');
is($mount{'the SELinux enforcing mount'}{context}, 'system_u:object_r:tftpdir_t:s0',
    'an enforcing service node labels the tftpdir tftpdir_t');
is($all{'the fstab entry'}{timeo}, '14', 'the fstab entry of the tftpdir keeps timeo=14');
ok(exists $all{'the fstab entry'}{intr}, 'the fstab entry of the tftpdir keeps intr');

done_testing();
