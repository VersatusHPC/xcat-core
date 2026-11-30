#!/usr/bin/env perl

# A service node mounts the tftpdir of its master over NFS and serves the iPXE node scripts from
# it over http. nodeset on the master rewrites a script in place. httpd on the service node takes
# the length of its reply from stat(), so an attribute cached by the NFS client sends the length
# of the old script.

use strict;
use warnings;

use FindBin;
use Test::More;

use lib "$FindBin::Bin/../../perl-xCAT";
use xCAT::FstabUtils;

sub options { return { map { my ($k, $v) = split(/=/, $_, 2); ($k => $v) } split(/,/, $_[0]) } }

foreach my $case ([ 'the mount', xCAT::FstabUtils::tftpdir_mount_options(0) ],
    [ 'the NFSv4 mount', xCAT::FstabUtils::tftpdir_mount_options(1) ],
    [ 'the fstab entry', xCAT::FstabUtils::tftpdir_fstab_options() ])
{
    my ($what, $opts) = @$case;
    is(options($opts)->{actimeo}, '0', "$what of the tftpdir does not cache attributes");
}

is_deeply(options(xCAT::FstabUtils::tftpdir_mount_options(0)), { rw => undef, nolock => undef, actimeo => 0 },
    'the mount of the tftpdir keeps rw and nolock');
is(options(xCAT::FstabUtils::tftpdir_mount_options(1))->{vers}, '4', 'useNFSv4onAIX asks for NFS version 4');
is_deeply(options(xCAT::FstabUtils::tftpdir_fstab_options()), { timeo => 14, intr => undef, actimeo => 0 },
    'the fstab entry of the tftpdir keeps timeo and intr');

done_testing();
