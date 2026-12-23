package com.xd.xdial.android;

import java.net.Inet6Address;
import java.net.InetAddress;

import org.junit.Test;

public final class UnderlayDNSTest {
 @Test
 public void scopesLinkLocalAddressesToCurrentNetwork()throws Exception{
  byte[] linkLocal=InetAddress.getByName("fe80::5").getAddress();
  equal("fe80:0:0:0:0:0:0:5%301",UnderlayDNS.address(InetAddress.getByAddress(linkLocal),301));
  equal("fe80:0:0:0:0:0:0:5%301",UnderlayDNS.address(Inet6Address.getByAddress(null,linkLocal,7),301));
  equal("2001:db8:0:0:0:0:0:53",UnderlayDNS.address(InetAddress.getByName("2001:db8::53"),301));
  equal("192.168.1.1",UnderlayDNS.address(InetAddress.getByName("192.168.1.1"),301));
  equal("fe80:0:0:0:0:0:0:5",UnderlayDNS.address(InetAddress.getByAddress(linkLocal),0));
 }
 private static void equal(String want,String got){if(!want.equals(got))throw new AssertionError(got);}
}
