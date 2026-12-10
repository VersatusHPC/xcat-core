#!/usr/bin/env perl
#
# What makegocons does to goconserver before it sends a request.
#
# goconserver reads its certificate and its CA once, at start. xcatconfig -c writes a new CA and
# a new server certificate while goconserver runs, so the running instance can no longer complete
# a TLS handshake with xCAT, and every makegocons fails until goconserver restarts.
use strict;
use warnings;

use FindBin;
use lib "$FindBin::Bin/../../perl-xCAT";

use Test::More;

use xCAT::GoconserverPolicy qw(start_action started_at);

my $start = 1_000_000;

is( start_action( 0, 0, undef ), 'build', 'a configuration xCAT did not write is rebuilt' );
is( start_action( 1, 0, $start, $start - 60 ), 'build',
    'and it is rebuilt when goconserver already runs on it' );
is( start_action( 0, 1, undef, $start - 60 ), 'restart', 'a stopped goconserver is started' );

is( start_action( 1, 1, $start, $start - 60, $start - 30 ), '',
    'a goconserver started after the TLS files were written is used as it is' );

is( start_action( 1, 1, $start, $start - 60, $start + 8 ), 'restart',
    'a goconserver started before the CA was written again is restarted' );
is( start_action( 1, 1, $start, $start + 8, $start - 60 ), 'restart',
    'and so is one started before the server certificate was written again' );
is( start_action( 1, 1, $start, $start ), 'restart',
    'a TLS file written in the second goconserver started counts as newer' );
is( start_action( 1, 1, undef, $start - 60 ), 'restart',
    'a goconserver whose start time is unknown is restarted' );

is( started_at( 5000, "  120\n" ), 4880, 'the start time is now minus the elapsed time' );
is( started_at( 5000, " 30\n 400\n" ), 4600, 'the oldest of two processes decides' );
is( started_at( 5000, '' ),  undef, 'no process gives no start time' );
is( started_at( 5000, undef ), undef, 'and so does no output at all' );

done_testing();
