# IBM(c) 2026 EPL license http://www.eclipse.org/legal/epl-v10.html
package xCAT::FstabUtils;

use strict;
use warnings;

# fsck checks block devices only. systemd-fstab-generator logs an error for each entry of
# another type that asks for a check.
my %NO_FSCK = map { $_ => 1 } qw(
  nfs nfs4 cifs smb3 tmpfs ramfs proc sysfs devpts devtmpfs aufs overlay swap none
);

#-------------------------------------------------------------------------------

=head3 fsck_pass

    Descriptions:
        Return the fsck pass number (the sixth fstab field) for a file system.
    Arguments:
        $vfstype: the file system type (third fstab field)
        $file:    the mount point (second fstab field)
    Returns:
        0 for a network or pseudo file system, 1 for /, 2 for the others

=cut

#-------------------------------------------------------------------------------
sub fsck_pass {
    my ($vfstype, $file) = @_;
    return 0 if $NO_FSCK{ lc($vfstype) };
    return ($file eq '/') ? 1 : 2;
}

#-------------------------------------------------------------------------------

=head3 entry

    Descriptions:
        Return one fstab line, with dump 0 and the pass from fsck_pass.
    Arguments:
        $spec, $file, $vfstype, $mntops: the first four fstab fields
    Returns:
        The line, with a trailing newline

=cut

#-------------------------------------------------------------------------------
sub entry {
    my ($spec, $file, $vfstype, $mntops) = @_;
    return join(' ', $spec, $file, $vfstype, $mntops, 0, fsck_pass($vfstype, $file)) . "\n";
}

#-------------------------------------------------------------------------------

=head3 diskless_fstab

    Descriptions:
        Return the fstab text that genimage writes into a diskless image.
    Arguments:
        $rootfs_name: the spec of the / entry, <profile>_<arch>
        $tmpopts:     the mount options of /tmp and /var/tmp, or undef for no such entries
    Returns:
        The fstab text

=cut

#-------------------------------------------------------------------------------
sub diskless_fstab {
    my ($rootfs_name, $tmpopts) = @_;
    my @lines = (
        entry('devpts', '/dev/pts', 'devpts', 'gid=5,mode=620'),
        entry('tmpfs',  '/dev/shm', 'tmpfs',  'defaults'),
        entry('proc',   '/proc',    'proc',   'defaults'),
        entry('sysfs',  '/sys',     'sysfs',  'defaults'),
    );
    if (defined($tmpopts)) {
        push @lines, entry('tmpfs', '/tmp',     'tmpfs', $tmpopts);
        push @lines, entry('tmpfs', '/var/tmp', 'tmpfs', $tmpopts);
    }

    # statelite.pm finds the / entry by this spec and changes rw to ro.
    push @lines, entry($rootfs_name, '/', 'tmpfs', 'rw');
    return join('', @lines);
}

#-------------------------------------------------------------------------------

=head3 set_entry

    Descriptions:
        Put one entry into a list of fstab lines. Each line with the same spec and
        mount point is replaced. When there is no such line, the entry is appended.
    Arguments:
        $lines:   reference to the list of lines, each with its newline
        $spec, $file, $vfstype, $mntops: the first four fstab fields
    Returns:
        (reference to the new list of lines, 1 if the list changed or 0)

=cut

#-------------------------------------------------------------------------------
sub set_entry {
    my ($lines, $spec, $file, $vfstype, $mntops) = @_;
    my $new = entry($spec, $file, $vfstype, $mntops);
    my @out;
    my $found = 0;
    foreach my $line (@$lines) {
        my @f = split(' ', $line);
        if (@f >= 2 && $f[0] eq $spec && $f[1] eq $file) {
            next if $found;
            push @out, $new;
            $found = 1;
            next;
        }
        push @out, $line;
    }
    if (!$found) {
        if (@out && $out[-1] !~ /\n\z/) {
            $out[-1] .= "\n";
        }
        push @out, $new;
    }
    my $changed = (join('', @out) ne join('', @$lines)) ? 1 : 0;
    return (\@out, $changed);
}

#-------------------------------------------------------------------------------

=head3 update_file

    Descriptions:
        Apply set_entry to an fstab file. The file is written only when it changes.
    Arguments:
        $path: the fstab file
        $spec, $file, $vfstype, $mntops: the first four fstab fields
    Returns:
        1 if the file changed, 0 if not, undef on an error

=cut

#-------------------------------------------------------------------------------
sub update_file {
    my ($path, @fields) = @_;
    my @lines;
    if (-e $path) {
        open(my $in, '<', $path) or return undef;
        @lines = <$in>;
        close($in);
    }
    my ($out, $changed) = set_entry(\@lines, @fields);
    return 0 unless $changed;

    my $tmp = "$path.xcattmp";
    open(my $fh, '>', $tmp) or return undef;
    print $fh @$out;
    close($fh) or return undef;
    rename($tmp, $path) or return undef;
    return 1;
}

# nodeset on the master rewrites the node boot scripts in place. httpd on a service node takes the
# length of its reply from stat(), so a cached attribute sends the length of the old script.
# Only file attributes: actimeo=0 also drops the directory cache, and a stat then sends
# GETATTR for the directories of the path as well.
my $TFTPDIR_NO_ATTR_CACHE = 'acregmin=0,acregmax=0';

#-------------------------------------------------------------------------------

=head3 tftpdir_mount_options

    Descriptions:
        Return the options with which a service node mounts the tftpdir of its master.
    Arguments:
        $nfsv4: true to ask for NFS version 4
    Returns:
        The mount options

=cut

#-------------------------------------------------------------------------------
sub tftpdir_mount_options {
    my ($nfsv4) = @_;
    my $options = $nfsv4 ? 'vers=4,rw,nolock' : 'rw,nolock';
    return "$options,$TFTPDIR_NO_ATTR_CACHE";
}

#-------------------------------------------------------------------------------

=head3 tftpdir_mount_command

    Descriptions:
        Return the command with which a service node mounts the tftpdir of its master.
    Arguments:
        $tftphost:     the NFS server of the tftpdir
        $tftpdir:      the tftpdir, the same path on both sides
        $nfsv4:        true to ask for NFS version 4
        $selinux_mode: the SELinux mode of the service node, or undef
    Returns:
        The mount command

=cut

#-------------------------------------------------------------------------------
sub tftpdir_mount_command {
    my ($tftphost, $tftpdir, $nfsv4, $selinux_mode) = @_;
    require xCAT::SELinux;
    my $options = xCAT::SELinux->nfs_mount_options(tftpdir_mount_options($nfsv4),
        'tftpdir_t', $selinux_mode);
    return "mount -o $options $tftphost:$tftpdir $tftpdir";
}

#-------------------------------------------------------------------------------

=head3 tftpdir_fstab_options

    Descriptions:
        Return the mount options of the tftpdir entry in the fstab of a service node.
    Arguments:
        None
    Returns:
        The mount options

=cut

#-------------------------------------------------------------------------------
sub tftpdir_fstab_options {
    return "timeo=14,intr,$TFTPDIR_NO_ATTR_CACHE";
}

1;
