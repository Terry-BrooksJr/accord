from enum import StrEnum
from plaid import (
    Plaid,
    PlaidEnvironment,
    AsyncPlaid,
    LinkTokenCreateResponse,
    ItemPublicTokenExchangeResponse,
    SandboxPublicTokenCreateResponse,
)
from typing import List, Optional
import json
from collections.abc import Sequence
from plaid import Products, CountryCode
from accord_integrations.exceptions import AmbiguousInstitutionError

class PlaidClient:
    PLAID_BASE_URLS = {
        PlaidEnvironment.SANDBOX: "https://sandbox.plaid.com",
        PlaidEnvironment.PRODUCTION: "https://production.plaid.com",
    }

    def __init__(
        self,
        client_id: str,
        secret: str,
        enviornment: PlaidEnvironment,
        plaid_API_version: str = None,
        timeout: int = 30,
        num_of_retries: int = 3,
    ):
        """Create a client for communicating with Plaid services. The client uses the supplied credentials, environment, and API version for its requests.

        Args:
            client_id: The identifier used to authenticate with Plaid.
            secret: The secret used to authenticate with Plaid.
            enviornment: The Plaid environment to use for requests.
            plaid_API_version: The Plaid API version to use, or None to use the default version ("2020-09-14").
        """
        self._client_id = client_id
        self._secret = secret
        self._enviornment = enviornment
        self._api_version = (
            "2020-09-14" if plaid_API_version is None else plaid_API_version
        )
        self._timeout = 30 if timeout == 30 else timeout
        self._retry_limit = 3 if num_of_retries == 3 else num_of_retries
        self._client = AsyncPlaid(
            client_id=self._client_id,
            secret=self._secret,
            environment=self._enviornment,
            version=self._api_version,
            timeout=self._timeout,
            max_retries=self._retry_limit,
        )

    async def _get_institution_id(
        self,
        institution_name: str,
        products: Sequence[Products] = None,
        country_codes: Sequence[CountryCode] = None,
    ) -> Optional[str]:
        """Find the identifier of a financial institution by name. The search can be limited to specific products and country codes.

        Args:
            institution_name: The name of the financial institution to find.
            products: The Plaid products supported by the institution, or None to search for transactions support.
            country_codes: The countries where the institution should operate, or None to search in the United States.

        Returns:
            The institution identifier if a matching institution is found, or None otherwise.
        """
        if products is None:
            products = ["transactions"]
        if country_codes is None:
            country_codes = ["US"]
        response = await self._client.institutions.search(
                query=institution_name, products=products, country_codes=country_codes
            )
        institutions = (
            response.get("institutions", []) if isinstance(response, dict) else []
        )
        if not institutions:
            return None
        if len(institutions) > 1:
            raise AmbiguousInstitutionError(f"Single Insitution Not Found. Found {len(institutions)} options.")  
        for institution in institutions:
            if not isinstance(institution, dict):
                return None
            return institution.get("institution_id")

    async def create_link_token(
        self,
        user_id: str,
    ) -> LinkTokenCreateResponse:
        """Create a link token for a user to begin a Plaid Link session. The token enables the user to connect a financial institution through the Plaid workflow.

        Args:
            user_id: The identifier of the user creating the Link session.

        Returns:
            The Link token response returned by Plaid.
        """
        raise NotImplementedError

    async def exchange_public_token(
        self,
        public_token: str,
    ) -> ItemPublicTokenExchangeResponse:
        """Exchange a public token for a Plaid item access token. The response contains the credentials needed to access the linked financial account.

        Args:
            public_token: The public token received from the Plaid Link flow.

        Returns:
            The response containing the item's access token and metadata.
        """
        return await self._client.item.exchange_public_token(
                public_token=public_token
    
        )

    async def create_sandbox_public_token(
        self,
        institution_id: str,
    ) -> str:
        """Create a public token for a Plaid sandbox institution. The token can be used to test the public-token exchange flow.

        Args:
            institution_id: The identifier of the sandbox institution.

        Returns:
            The public token response for the institution.
        """
        pt_response = await self._client.sandbox.create_public_token(
            institution_id=institution_id,
            initial_products=["transactions"],
        )
        return pt_response.public_token
