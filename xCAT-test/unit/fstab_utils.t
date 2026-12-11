#!/usr/bin/env perl
# xCAT::FstabUtils writes the fstab of a diskless image and the NFS entries of a service node.
# Each case reads back the lines that the subs return or write.

use strict;
use warnings;

use FindBin;
use lib "$FindBin::Bin/../../perl-xCAT";

use File::Slurper qw(read_text write_text);
use File::Temp qw(tempdir);
use Test::More;

use xCAT::FstabUtils;

# Split fstab text into one array of six fields per entry.
sub entries {
    my ($text) = @_;
    return [ map { [ split(' ', $_) ] } grep { /\S/ && !/^\s*#/ } split(/\n/, $text) ];
}

# Diskless image, as rh and sles genimage write it.
is_deeply(
    entries(xCAT::FstabUtils::diskless_fstab('compute_x86_64', 'defaults,size=10m')),
    [
        [ 'devpts',         '/dev/pts', 'devpts', 'gid=5,mode=620',    0, 0 ],
        [ 'tmpfs',          '/dev/shm', 'tmpfs',  'defaults',          0, 0 ],
        [ 'proc',           '/proc',    'proc',   'defaults',          0, 0 ],
        [ 'sysfs',          '/sys',     'sysfs',  'defaults',          0, 0 ],
        [ 'tmpfs',          '/tmp',     'tmpfs',  'defaults,size=10m', 0, 0 ],
        [ 'tmpfs',          '/var/tmp', 'tmpfs',  'defaults,size=10m', 0, 0 ],
        [ 'compute_x86_64', '/',        'tmpfs',  'rw',                0, 0 ],
    ],
    'a diskless image gets the kernel file systems, /tmp, /var/tmp and a tmpfs root'
);

# rh genimage on a systemd image passes no /tmp options.
is_deeply(
    [ map { $_->[1] } @{ entries(xCAT::FstabUtils::diskless_fstab('compute_x86_64', undef)) } ],
    [ '/dev/pts', '/dev/shm', '/proc', '/sys', '/' ],
    'a diskless image without /tmp options gets no /tmp and no /var/tmp entry'
);

# statelite.pm finds the root entry by the line prefix <profile>_<arch> and changes rw to ro.
{
    my $text = xCAT::FstabUtils::diskless_fstab('service_ppc64le', 'defaults');
    my @root = grep { /^service_ppc64le\b/ } split(/\n/, $text);
    is(scalar @root, 1, 'a statelite image has one line that starts with the root file system name');
    is_deeply([ split(' ', $root[0]) ], [ 'service_ppc64le', '/', 'tmpfs', 'rw', 0, 0 ],
        'the statelite root line is the / entry, mounted rw');
}

# Service node: AAsn.pm puts the NFS entries of the installdir and the tftpdir into /etc/fstab.
{
    my $dir   = tempdir(CLEANUP => 1);
    my $fstab = "$dir/fstab";
    write_text($fstab, "/dev/sda1 / xfs defaults 0 1\n");

    is(xCAT::FstabUtils::update_file($fstab, 'mn:/tftpboot', '/tftpboot', 'nfs',
            xCAT::FstabUtils::tftpdir_fstab_options()),
        1, 'a new tftpdir entry changes the fstab');
    is(xCAT::FstabUtils::update_file($fstab, 'mn:/install', '/install', 'nfs', 'timeo=14,intr'),
        1, 'a new installdir entry changes the fstab');
    is_deeply(
        entries(read_text($fstab)),
        [
            [ '/dev/sda1',    '/',         'xfs', 'defaults',      0, 1 ],
            [ 'mn:/tftpboot', '/tftpboot', 'nfs', 'timeo=14,intr,acregmin=0,acregmax=0', 0, 0 ],
            [ 'mn:/install',  '/install',  'nfs', 'timeo=14,intr', 0, 0 ],
        ],
        'a service node fstab keeps its own entries and gets the NFS entries with dump 0 and pass 0'
    );

    is(xCAT::FstabUtils::update_file($fstab, 'mn:/tftpboot', '/tftpboot', 'nfs',
            xCAT::FstabUtils::tftpdir_fstab_options()),
        0, 'the same tftpdir entry again does not change the fstab');

    is(xCAT::FstabUtils::update_file($fstab, 'mn:/install', '/install', 'nfs', 'timeo=14,intr,context=x'),
        1, 'new options for the installdir change the fstab');
    my @install = grep { $_->[1] eq '/install' } @{ entries(read_text($fstab)) };
    is_deeply(\@install, [ [ 'mn:/install', '/install', 'nfs', 'timeo=14,intr,context=x', 0, 0 ] ],
        'new options replace the installdir entry instead of adding a second one');
}

# A hand-edited fstab can hold the same entry twice, and can end without a newline.
{
    my $dir   = tempdir(CLEANUP => 1);
    my $fstab = "$dir/fstab";
    write_text($fstab, "mn:/tftpboot /tftpboot nfs rw 0 0\nmn:/tftpboot /tftpboot nfs ro 0 0\nLABEL=data /data ext4 defaults 0 2");

    xCAT::FstabUtils::update_file($fstab, 'mn:/tftpboot', '/tftpboot', 'nfs', 'timeo=14,intr');
    is_deeply(
        entries(read_text($fstab)),
        [
            [ 'mn:/tftpboot', '/tftpboot', 'nfs',  'timeo=14,intr', 0, 0 ],
            [ 'LABEL=data',   '/data',     'ext4', 'defaults',      0, 2 ],
        ],
        'two lines for the tftpdir become one, and the last entry keeps its own line'
    );
}

is(xCAT::FstabUtils::update_file(tempdir(CLEANUP => 1) . '/no/such/dir/fstab', 'mn:/x', '/x', 'nfs', 'rw'),
    undef, 'an fstab that cannot be written returns undef');

done_testing();
