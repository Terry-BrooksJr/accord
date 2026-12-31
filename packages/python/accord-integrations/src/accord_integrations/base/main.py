import os

from fastapi import FastAPI
from plaid import Plaid, PlaidEnvironment

app = FastAPI()

client = Plaid(
    environment=PlaidEnvironment.SANDBOX,
    client_id=os.environ["PLAID_CLIENT_ID"],
    secret=os.environ["PLAID_SECRET"],
)
