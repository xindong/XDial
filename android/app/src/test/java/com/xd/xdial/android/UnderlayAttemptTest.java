package com.xd.xdial.android;

import org.junit.Test;

public final class UnderlayAttemptTest {
 private static void check(boolean condition,String event){if(!condition)throw new AssertionError(event);}

 private static void matrix(boolean changed){
  for(boolean stopped:new boolean[]{false,true}){
   for(boolean denied:new boolean[]{false,true}){
    boolean allowed=!stopped&&!denied;
    check(!UnderlayAttempt.retryable(stopped,denied,false,false,changed),"terminal failure");
    check(UnderlayAttempt.retryable(stopped,denied,true,false,changed)==allowed,"transient failure");
    check(UnderlayAttempt.retryable(stopped,denied,false,true,changed)==(allowed&&changed),"unknown transport failure");
   }
  }
 }

 @Test
 public void retriesEligibleFailuresAcrossNetworkChanges(){
  UnderlayAttempt<String,String> attempt=new UnderlayAttempt<>();
  check(!attempt.changed(null),"no attempt");
  attempt.available("cellular");
  attempt.begin("cellular","v4+v6");
  attempt.available("cellular");
  attempt.lost("old-wifi");
  check(!attempt.changed("v4+v6"),"duplicate and unrelated callbacks");
  matrix(attempt.changed("v4+v6"));
  check(attempt.changed(null),"network gone before callback");
  check(attempt.changed("v6"),"same network, different links");
  attempt.available("wifi");
  check(attempt.changed("v4+v6"),"cellular still online when Wi-Fi takes over");
  matrix(attempt.changed("v4+v6"));
  attempt.available("cellular");
  check(attempt.changed("v4+v6"),"round trip is still a handover");
  attempt.begin("cellular","v4+v6");
  check(!attempt.changed("v4+v6"),"new attempt resets previous change");
  attempt.lost("cellular");
  check(attempt.changed("v4+v6"),"loss callback precedes link removal");
  attempt.available("wifi");
  attempt.begin("cellular","v4+v6");
  check(attempt.changed("v4+v6"),"handover queued before worker captured old network");
  attempt.clear();
  check(attempt.network()==null&&!attempt.changed(null),"cleared after teardown");
 }
}
