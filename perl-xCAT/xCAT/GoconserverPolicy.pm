# IBM(c) 2026 EPL license http://www.eclipse.org/legal/epl-v10.html
package xCAT::GoconserverPolicy;

use strict;
use warnings;

use Exporter 'import';
our @EXPORT_OK = qw(start_action started_at);

#-------------------------------------------------------------------------------

=head3 start_action

    Descriptions:
        What makegocons, or a service node at xcatd start, must do to goconserver
        before it sends goconserver a request.
    Arguments:
        $running    - true when a goconserver process runs
        $ready      - true when /etc/goconserver/server.conf was written by xCAT
        $started    - the epoch second the running goconserver started, or undef
        @tls_mtimes - the mtimes of the TLS files server.conf names
    Returns:
        'build'   - write the xCAT configuration, then restart goconserver
        'restart' - restart goconserver
        ''        - the running goconserver can serve the request

=cut

#-------------------------------------------------------------------------------
sub start_action {
    my ($running, $ready, $started, @tls_mtimes) = @_;

    return 'build'   unless $ready;
    return 'restart' unless $running;
    # goconserver reads its TLS files only at start, and xcatconfig -c writes them again.
    return 'restart' unless defined $started;
    return 'restart' if grep { defined $_ && $_ >= $started } @tls_mtimes;
    return '';
}

#-------------------------------------------------------------------------------

=head3 started_at

    Descriptions:
        The start time of the oldest goconserver process.
    Arguments:
        $now    - the current epoch second
        $etimes - the output of "ps -C goconserver -o etimes=", one elapsed time per line
    Returns:
        an epoch second, or undef when the output names no process

=cut

#-------------------------------------------------------------------------------
sub started_at {
    my ($now, $etimes) = @_;

    my @elapsed = grep { /^\d+$/ } map { s/^\s+|\s+$//gr } split /\n/, ($etimes // '');
    return undef unless @elapsed;
    my ($oldest) = sort { $b <=> $a } @elapsed;
    return $now - $oldest;
}

1;
