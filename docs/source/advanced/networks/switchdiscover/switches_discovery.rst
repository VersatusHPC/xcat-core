Discovering Switches
--------------------

Use switchdiscover command to discover the switches that are attached to the neighboring subnets on xCAT management node. ::

    switchdiscover [noderange|--range ip_ranges][-s scan_methods][-r|-x|-z][-w]

where the scan_methods can be **nmap**, **snmp", or **lldp** . The default is **nmap**. (**nmap** comes from most os distribution.)

To discover switches over the IP range 10.4.25.0/24 and 192.168.0.0/24, use the following command: ::

    # switchdiscover --range 10.4.25.0/24,192.168.0.0/24
    Discovering switches using nmap...
    ip              name                    vendor                  mac
    ------------    ------------            ------------            ------------
    192.168.0.131   switch_192_168_0_131    Mellanox Technologie    00:02:C9:AA:00:53
    10.4.25.1       switch_10_4_25_1        Juniper networks        2C:6B:F5:00:11:22

If -w flag is specified, the command will write the discovered switches into xCAT databases. If the command above was executed with **-w** the following switch objects would be created: ::

    # lsdef switch_name
    Object name: switch_name
    groups=switch
    ip=switch_ip
    mgt=switch
    nodetype=switch
    switchtype=switch_vendor

The **Ip** address is stored in the hosts table. You can run the following command to add the IP addresses in the **/etc/hosts** ::

    makehosts

The discovery process works with the following four kind of switches: ::

    Mellanox (IB and Ethernet switches)
    Cisco
    BNT
    Juniper

The ``switchdiscover`` command can display the output in xml format, stanza format and normal list format. See the man pages for this command for details.


Discovering Cisco Catalyst Switches with SNMP
`````````````````````````````````````````````

With ``-s snmp``, ``switchdiscover`` reads the system description (sysDescr) and the system name (sysName) of each device with SNMPv1. A sysDescr that contains ``Cisco``, for example ``Cisco IOS Software`` on a Catalyst with IOS or IOS-XE, gives ``switchtype=Cisco``. The sysName becomes the object name.

Before the scan:

* The ``xCAT`` package installs ``snmpwalk`` on the management node: ``net-snmp-utils`` on EL, ``net-snmp`` on openEuler and SLES, ``snmp`` on Ubuntu. An older management node without it stops the scan with ``snmpwalk is not available``.
* Enable SNMPv1 read access on the switch. ``switchdiscover`` tries the community from ``-c``, then the ``snmpc`` site attribute, then ``public``. For example, on the switch: ::

    snmp-server community public RO

To discover a Catalyst switch at 10.4.25.2 and write it into the xCAT database: ::

    # switchdiscover --range 10.4.25.2 -s snmp -w
    # lsdef -t node -o <sysName> -i switchtype,snmppassword
        switchtype=Cisco
        snmppassword=public

``-w`` stores the community that answered in ``snmppassword`` (``switches.password``).
