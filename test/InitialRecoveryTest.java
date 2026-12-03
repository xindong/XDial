package com.xd.xdial.android;

public final class InitialRecoveryTest {
 private static void check(boolean condition){if(!condition)throw new AssertionError();}
 public static void main(String[] args){
  InitialRecovery recovery=new InitialRecovery();
  recovery.waitForChange("wifi");
  check(!recovery.recovered("wifi",false));
  check(!recovery.recovered("",false));
  check(recovery.recovered("wifi",false));
  check(!recovery.recovered("wifi",true));
  recovery.waitForChange("wifi");check(recovery.recovered("mobile",false));
  recovery.waitForChange("wifi");check(recovery.recovered("wifi",true));
  recovery.waitForChange("wifi");recovery.cancel();check(!recovery.recovered("mobile",true));
  recovery.waitForChange("");check(!recovery.recovered("",true));check(recovery.recovered("wifi",false));
 }
}
