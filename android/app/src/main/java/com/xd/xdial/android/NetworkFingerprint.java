package com.xd.xdial.android;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;

/** Pure Java normalization of the stable underlay facts collected by Android. */
final class NetworkFingerprint {
 private NetworkFingerprint() {}

 static String from(long networkHandle,String interfaceName,List<String> addresses,
   List<String> dns,List<String> routes) {
  List<String> sortedAddresses=new ArrayList<>(addresses);
  List<String> sortedRoutes=new ArrayList<>(routes);
  Collections.sort(sortedAddresses);
  Collections.sort(sortedRoutes);
  return "handle="+networkHandle+";interface="+safe(interfaceName)
   +";addresses="+String.join(",",sortedAddresses)
   +";dns="+String.join(",",dns)
   +";routes="+String.join(",",sortedRoutes);
 }

 private static String safe(String value){return value==null?"":value;}
}
