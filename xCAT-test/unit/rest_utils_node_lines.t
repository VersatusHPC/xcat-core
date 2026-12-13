#!/usr/bin/env perl
#
# xdsh sends what one read of the stderr pipe returned as one error message. When a node writes
# two stderr lines close together, that message holds both lines, and REST nodeshell dropped it.

use strict;
use warnings;

use FindBin;
use lib "$FindBin::Bin/../../perl-xCAT";

use Test::More tests => 4;

use xCAT::RestUtils;

is_deeply(
    xCAT::RestUtils::node_lines('cn1: out1', 'cn1: ls: cannot access /x'),
    { cn1 => [ ' out1', ' ls: cannot access /x' ] },
    'one line per message groups each line under its node');

is_deeply(
    xCAT::RestUtils::node_lines('cn1: out1', "cn1: bash: warning: setlocale\ncn1: ls: cannot access /x"),
    { cn1 => [ ' out1', ' bash: warning: setlocale', ' ls: cannot access /x' ] },
    'a message with two lines gives both lines');

is_deeply(
    xCAT::RestUtils::node_lines("cn1: a\ncn2: b"),
    { cn1 => [' a'], cn2 => [' b'] },
    'a message with lines from two nodes groups each line under its own node');

is(xCAT::RestUtils::node_lines('no node prefix here'), undef,
    'output that names no node gives undef');
