package com.xd.xdial.android;

import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.IpPrefix;
import android.net.RouteInfo;
import java.net.InetAddress;
import org.junit.Test;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotEquals;

public final class NetworkFingerprintTest {
 private static LinkProperties links(String iface,String address,String dns) throws Exception {
  LinkProperties result=new LinkProperties();
  result.setInterfaceName(iface);
  result.addLinkAddress(new LinkAddress(InetAddress.getByName(address),24));
  result.addDnsServer(InetAddress.getByName(dns));
  return result;
 }

 @Test public void ignoresOrderingOfStableFacts() throws Exception {
  LinkProperties first=links("rmnet0","192.0.2.10","192.0.2.53");
  LinkProperties second=links("rmnet0","192.0.2.10","192.0.2.53");
  first.addLinkAddress(new LinkAddress(InetAddress.getByName("192.0.2.11"),24));
  second.addLinkAddress(new LinkAddress(InetAddress.getByName("192.0.2.11"),24));
  first.addDnsServer(InetAddress.getByName("192.0.2.54"));
  second.addDnsServer(InetAddress.getByName("192.0.2.54"));
  assertEquals(NetworkFingerprint.from(first),NetworkFingerprint.from(second));
 }

 @Test public void changesWhenInterfaceOrAddressChanges() throws Exception {
  String original=NetworkFingerprint.from(links("rmnet0","192.0.2.10","192.0.2.53"));
  assertNotEquals(original,NetworkFingerprint.from(links("rmnet1","192.0.2.10","192.0.2.53")));
  assertNotEquals(original,NetworkFingerprint.from(links("rmnet0","192.0.2.11","192.0.2.53")));
 }

 @Test public void includesRoutesInTheIdentity() throws Exception {
  LinkProperties first=links("rmnet0","192.0.2.10","192.0.2.53");
  LinkProperties second=links("rmnet0","192.0.2.10","192.0.2.53");
  first.addRoute(new RouteInfo(new IpPrefix(InetAddress.getByName("0.0.0.0"),0),
   InetAddress.getByName("192.0.2.1"),"rmnet0"));
  second.addRoute(new RouteInfo(new IpPrefix(InetAddress.getByName("0.0.0.0"),0),
   InetAddress.getByName("192.0.2.254"),"rmnet0"));
  assertNotEquals(NetworkFingerprint.from(first),NetworkFingerprint.from(second));
 }
}
