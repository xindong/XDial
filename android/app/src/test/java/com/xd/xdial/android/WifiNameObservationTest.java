package com.xd.xdial.android;

import org.junit.Test;

public final class WifiNameObservationTest {
 private static void expect(String expected,String actual,String event){
  if(!expected.equals(actual))throw new AssertionError(event);
 }

 @Test
 public void keepsStableWifiAcrossMissingSamples(){
  WifiNameObservation wifi=new WifiNameObservation();
  String path="wlan0:[192.0.2.1]";
  expect("",wifi.observe(1,path,"",0),"first observation must allow region lookup");
  // Office Wi-Fi wins over CN. A missing sample must not trigger CN and then Office again.
  for(int i=0;i<6;i++){
   String sample=i%2==0?"Office":"";
   expect("Office",wifi.observe(1,path,sample,5000L*i),"unstable Wi-Fi sample "+i);
  }
  expect("Office",wifi.observe(1,path,"",34999),"missing samples do not refresh the deadline");
  expect("",wifi.observe(1,path,"",35000),"sustained loss must allow region lookup");
  expect("Office",wifi.observe(1,path,"Office",36000),"name restored");
  expect("Home",wifi.observe(1,path,"Home",37000),"different known name wins immediately");
  expect("",wifi.observe(2,path,"",38000),"different Android network");
  wifi.observe(2,path,"Home",39000);
  expect("",wifi.observe(2,"wlan0:[192.0.2.2]","",40000),"gateway changed");
  wifi.observe(2,path,"Home",41000);
  expect("",wifi.observe(2,"wlan1:[192.0.2.1]","",42000),"interface changed");
  wifi.observe(2,path,"Home",43000);
  wifi.clear();
  expect("",wifi.observe(2,path,"",44000),"network lost or permission revoked");
 }
}
