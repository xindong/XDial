package com.xd.xdial.android;

import java.util.Arrays;
import java.util.Collections;
import org.junit.Test;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotEquals;

public final class NetworkFingerprintTest {
 private static String fingerprint(long handle,String iface,String address,String dns,String route){
  return NetworkFingerprint.from(handle,iface,Collections.singletonList(address),
   Collections.singletonList(dns),Collections.singletonList(route));
 }

 @Test public void ignoresAddressAndRouteOrdering(){
  String first=NetworkFingerprint.from(7,"rmnet0",Arrays.asList("192.0.2.11/24","192.0.2.10/24"),Collections.singletonList("192.0.2.53"),Arrays.asList("0.0.0.0/0 via 192.0.2.1 dev rmnet0","192.0.2.0/24 via 0.0.0.0 dev rmnet0"));
  String second=NetworkFingerprint.from(7,"rmnet0",Arrays.asList("192.0.2.10/24","192.0.2.11/24"),Collections.singletonList("192.0.2.53"),Arrays.asList("192.0.2.0/24 via 0.0.0.0 dev rmnet0","0.0.0.0/0 via 192.0.2.1 dev rmnet0"));
  assertEquals(first,second);
 }

 @Test public void preservesDnsPriorityOrdering(){
  String first=NetworkFingerprint.from(7,"rmnet0",Collections.singletonList("192.0.2.10/24"),Arrays.asList("192.0.2.53","192.0.2.54"),Collections.singletonList("0.0.0.0/0 via 192.0.2.1 dev rmnet0"));
  String second=NetworkFingerprint.from(7,"rmnet0",Collections.singletonList("192.0.2.10/24"),Arrays.asList("192.0.2.54","192.0.2.53"),Collections.singletonList("0.0.0.0/0 via 192.0.2.1 dev rmnet0"));
  assertNotEquals(first,second);
 }

 @Test public void changesWhenHandleInterfaceAddressOrRouteChanges(){
  String original=fingerprint(7,"rmnet0","192.0.2.10/24","192.0.2.53","0.0.0.0/0 via 192.0.2.1 dev rmnet0");
  assertNotEquals(original,fingerprint(8,"rmnet0","192.0.2.10/24","192.0.2.53","0.0.0.0/0 via 192.0.2.1 dev rmnet0"));
  assertNotEquals(original,fingerprint(7,"rmnet1","192.0.2.10/24","192.0.2.53","0.0.0.0/0 via 192.0.2.1 dev rmnet1"));
  assertNotEquals(original,fingerprint(7,"rmnet0","192.0.2.11/24","192.0.2.53","0.0.0.0/0 via 192.0.2.1 dev rmnet0"));
  assertNotEquals(original,fingerprint(7,"rmnet0","192.0.2.10/24","192.0.2.53","0.0.0.0/0 via 192.0.2.254 dev rmnet0"));
 }
}
